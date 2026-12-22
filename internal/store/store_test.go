package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// The table definitions below are the Python bot's.
func TestImportFromPythonDatabase(t *testing.T) {
	ctx := context.Background()
	oldPath := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", oldPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.Exec(`
		CREATE TABLE users (user_id TEXT PRIMARY KEY, opted_in INTEGER, privacy_show INTEGER, quiet INTEGER);
		CREATE TABLE crumbs_ledger (id INTEGER PRIMARY KEY, user_id TEXT, kind TEXT, week_key TEXT, day_key TEXT,
			message_ts TEXT, ref TEXT, voided INTEGER, void_reason TEXT, source_ts REAL);
		CREATE TABLE appeals (id INTEGER PRIMARY KEY, user_id TEXT, ledger_event_id INTEGER, reason TEXT, status TEXT);
		CREATE TABLE bot_state (key TEXT PRIMARY KEY, value TEXT);
		INSERT INTO bot_state VALUES ('frozen', '1'), ('voice_enabled', '0');
		INSERT INTO users VALUES ('U1', 1, 1, 0);
		INSERT INTO crumbs_ledger VALUES
			(3, 'U1', 'thanks', '2026-W51', '2026-12-15', '1.1', 'U2', 0, '', 1.5),
			(4, 'U1', 'thanks', '2026-W51', '2026-12-15', '1.1', 'U2', 0, '', 1.6),
			(9, 'U1', 'star', '2026-W51', '2026-12-15', '', 'by U3: demo', 0, '', 2.0);
		INSERT INTO appeals VALUES (1, 'U1', 9, 'why', 'open');`)
	if err != nil {
		t.Fatal(err)
	}
	old.Close()

	s := open(t, filepath.Join(t.TempDir(), "new.db"))
	res, err := s.Import(ctx, oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if res != (ImportResult{Members: 1, Entries: 3, Appeals: 1}) {
		t.Fatalf("result = %+v", res)
	}
	live, err := s.Live(ctx, "U1")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(live["U1"]); got != 2 {
		t.Fatalf("live entries = %d, want the duplicate revoked", got)
	}
	if r, ok, _ := s.Record(ctx, 9); !ok || r.Kind != "star" {
		t.Fatal("ledger IDs were not preserved")
	}
	for _, key := range []string{"frozen", "muted"} {
		if v, _ := s.State(ctx, key); v != "1" {
			t.Errorf("%s = %q after import", key, v)
		}
	}
	if _, err := s.Import(ctx, oldPath); err == nil {
		t.Fatal("a second import was allowed")
	}
}

func TestVoiceLimitAndBackups(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := open(t, filepath.Join(dir, "a.db"))
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	for i, want := range []bool{true, true, false} {
		if got, err := s.UseVoice(ctx, "U1", now, 2); err != nil || got != want {
			t.Fatalf("call %d = %v, %v", i, got, err)
		}
	}
	backups := filepath.Join(dir, "backups")
	for day := range 4 {
		if err := s.Backup(ctx, backups, now.AddDate(0, 0, day), 2); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(backups, "*"))
	if len(files) != 2 {
		t.Fatalf("backups = %v", files)
	}
}

func TestPythonDatabaseIsNeverMigratedInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec("CREATE TABLE crumbs_ledger (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	old.Close()
	if s, err := Open(context.Background(), path); err == nil {
		s.Close()
		t.Fatal("opened the Python bot's database")
	}
}
