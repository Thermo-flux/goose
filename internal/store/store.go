// Package store is the only code that speaks SQL.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Thermo-flux/goose/internal/pond"
	_ "modernc.org/sqlite" // pure Go SQLite driver
)

// migrations are applied in order and never edited once released. To change the
// schema, append a new one.
var migrations = []string{`
CREATE TABLE members (
	user_id TEXT PRIMARY KEY,
	opted_in INTEGER NOT NULL DEFAULT 0,
	public INTEGER NOT NULL DEFAULT 0,
	quiet INTEGER NOT NULL DEFAULT 0,
	last_scored_at INTEGER NOT NULL DEFAULT 0,
	last_text TEXT NOT NULL DEFAULT ''
);
CREATE TABLE ledger (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	week TEXT NOT NULL,
	day TEXT NOT NULL,
	message_ts TEXT NOT NULL DEFAULT '',
	actor TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	voided INTEGER NOT NULL DEFAULT 0,
	void_reason TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX ledger_user ON ledger(user_id, voided);
-- One live entry per (what, for whom, on which message, from whom): redelivered
-- events and toggled reactions cannot be counted twice.
CREATE UNIQUE INDEX ledger_once ON ledger(kind, user_id, message_ts, actor)
	WHERE voided = 0 AND message_ts <> '';
CREATE TABLE messages (
	channel TEXT NOT NULL,
	ts TEXT NOT NULL,
	user_id TEXT NOT NULL,
	thread_ts TEXT NOT NULL DEFAULT '',
	seen_at INTEGER NOT NULL,
	PRIMARY KEY (channel, ts)
);
CREATE TABLE threads (channel TEXT NOT NULL, ts TEXT NOT NULL, seen_at INTEGER NOT NULL, PRIMARY KEY (channel, ts));
CREATE TABLE state (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE appeals (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id TEXT NOT NULL,
	ledger_id INTEGER NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	open INTEGER NOT NULL DEFAULT 1,
	note TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX appeals_once ON appeals(ledger_id) WHERE open = 1;
CREATE TABLE audit (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	actor TEXT NOT NULL,
	action TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE TABLE voice_usage (user_id TEXT NOT NULL, hour INTEGER NOT NULL, count INTEGER NOT NULL, PRIMARY KEY (user_id, hour));
`}

// Store is a SQLite database. It is safe for concurrent use.
type Store struct{ db *sql.DB }

// Open opens (creating if needed) the database and applies pending migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	// One connection serializes all access. At community scale that is simpler
	// than lock handling and still far faster than Slack.
	db.SetMaxOpenConns(1)
	// Migrating the Python bot's database in place would damage it for both bots.
	var python int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE name = 'crumbs_ledger'").Scan(&python); err != nil {
		db.Close()
		return nil, err
	}
	if python > 0 {
		db.Close()
		return nil, fmt.Errorf("%s belongs to the Python bot: point DB_PATH at a new file and use `goose import`", path)
	}
	s := &Store{db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("database is version %d, newer than this program understands", version)
	}
	for i := version; i < len(migrations); i++ {
		err := s.tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1))
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) exec(ctx context.Context, query string, args ...any) (int64, error) {
	r, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// Member is a person's preferences.
type Member struct {
	ID                     string
	OptedIn, Public, Quiet bool
}

// Member returns a member's preferences. Unknown people get the zero values and
// no row is created.
func (s *Store) Member(ctx context.Context, user string) (Member, error) {
	m := Member{ID: user}
	err := s.db.QueryRowContext(ctx, "SELECT opted_in, public, quiet FROM members WHERE user_id = ?", user).
		Scan(&m.OptedIn, &m.Public, &m.Quiet)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	return m, err
}

// SetMember saves a member's preferences.
func (s *Store) SetMember(ctx context.Context, m Member) error {
	_, err := s.exec(ctx, `INSERT INTO members (user_id, opted_in, public, quiet) VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET opted_in = excluded.opted_in, public = excluded.public, quiet = excluded.quiet`,
		m.ID, m.OptedIn, m.Public, m.Quiet)
	return err
}

// Members lists everyone who has joined.
func (s *Store) Members(ctx context.Context) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT user_id, opted_in, public, quiet FROM members WHERE opted_in = 1 ORDER BY user_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.OptedIn, &m.Public, &m.Quiet); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ClaimMessage applies the flood and repeat limits and, if the message passes,
// records it as the member's latest scored message.
func (s *Store) ClaimMessage(ctx context.Context, user, normalized string, now time.Time, flood, repeat time.Duration) (bool, error) {
	n, err := s.exec(ctx, `UPDATE members SET last_scored_at = ?1, last_text = ?2
		WHERE user_id = ?3 AND opted_in = 1 AND ?1 - last_scored_at >= ?4
		AND (last_text <> ?2 OR ?1 - last_scored_at >= ?5)`,
		now.Unix(), normalized, user, int64(flood.Seconds()), int64(repeat.Seconds()))
	return n == 1, err
}

// Record is a ledger entry.
type Record struct {
	ID        int64
	UserID    string
	Kind      pond.Kind
	Week, Day string
	MessageTS string
	Actor     string
	Reason    string
	Voided    bool
	Created   time.Time
}

// The voided column: 0 counts, revoked stays revoked, and unreacted may be
// earned again by reacting again.
const (
	revoked   = 1
	unreacted = 2
)

// Add appends a ledger entry. It returns id 0 when the same live entry exists,
// or when an identical one was revoked.
func (s *Store) Add(ctx context.Context, r Record) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO ledger
		(user_id, kind, week, day, message_ts, actor, reason, created_at)
		SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8
		WHERE ?5 = '' OR NOT EXISTS (SELECT 1 FROM ledger
			WHERE kind = ?2 AND user_id = ?1 AND message_ts = ?5 AND actor = ?6 AND voided = ?9)`,
		r.UserID, r.Kind, r.Week, r.Day, r.MessageTS, r.Actor, r.Reason, r.Created.Unix(), revoked)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, err
	}
	return res.LastInsertId()
}

const recordColumns = "id, user_id, kind, week, day, message_ts, actor, reason, voided <> 0, created_at"

func (s *Store) records(ctx context.Context, where string, args ...any) ([]Record, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+recordColumns+" FROM ledger "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		var created int64
		if err := rows.Scan(&r.ID, &r.UserID, &r.Kind, &r.Week, &r.Day, &r.MessageTS, &r.Actor, &r.Reason, &r.Voided, &created); err != nil {
			return nil, err
		}
		r.Created = time.Unix(created, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Record returns one ledger entry, or false if there is none.
func (s *Store) Record(ctx context.Context, id int64) (Record, bool, error) {
	r, err := s.records(ctx, "WHERE id = ?", id)
	if err != nil || len(r) == 0 {
		return Record{}, false, err
	}
	return r[0], true, nil
}

// Recent returns a member's latest entries, newest first.
func (s *Store) Recent(ctx context.Context, user string, limit int) ([]Record, error) {
	return s.records(ctx, "WHERE user_id = ? ORDER BY id DESC LIMIT ?", user, limit)
}

// Live returns the non-revoked entries for the given members in one query.
func (s *Store) Live(ctx context.Context, users ...string) (map[string][]pond.Entry, error) {
	out := map[string][]pond.Entry{}
	if len(users) == 0 {
		return out, nil
	}
	args := make([]any, len(users))
	for i, u := range users {
		args[i] = u
	}
	marks := strings.Join(slices.Repeat([]string{"?"}, len(users)), ",")
	rows, err := s.db.QueryContext(ctx, "SELECT user_id, kind, week, day FROM ledger WHERE voided = 0 AND user_id IN ("+marks+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var user string
		var e pond.Entry
		if err := rows.Scan(&user, &e.Kind, &e.Week, &e.Day); err != nil {
			return nil, err
		}
		out[user] = append(out[user], e)
	}
	return out, rows.Err()
}

// LiveKinds lists the kinds of entry that still count.
func (s *Store) LiveKinds(ctx context.Context) ([]pond.Kind, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT kind FROM ledger WHERE voided = 0")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pond.Kind
	for rows.Next() {
		var k pond.Kind
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// Void revokes an entry. It reports false if it was already revoked.
func (s *Store) Void(ctx context.Context, id int64, reason string) (bool, error) {
	n, err := s.exec(ctx, "UPDATE ledger SET voided = 1, void_reason = ? WHERE id = ? AND voided = 0", reason, id)
	return n == 1, err
}

// VoidReaction revokes the entry a removed reaction had created.
func (s *Store) VoidReaction(ctx context.Context, kind pond.Kind, author, messageTS, actor string) error {
	_, err := s.exec(ctx, `UPDATE ledger SET voided = ?, void_reason = 'reaction removed'
		WHERE voided = 0 AND kind = ? AND user_id = ? AND message_ts = ? AND actor = ?`, unreacted, kind, author, messageTS, actor)
	return err
}

// VoidMessage revokes everything earned by a deleted message.
func (s *Store) VoidMessage(ctx context.Context, messageTS string) error {
	if messageTS == "" {
		return nil
	}
	_, err := s.exec(ctx, "UPDATE ledger SET voided = 1, void_reason = 'message deleted' WHERE voided = 0 AND message_ts = ?", messageTS)
	return err
}

// SeeMessage remembers who wrote a message and in which thread (never its text).
func (s *Store) SeeMessage(ctx context.Context, channel, ts, user, threadTS string, now time.Time) error {
	_, err := s.exec(ctx, "INSERT OR IGNORE INTO messages (channel, ts, user_id, thread_ts, seen_at) VALUES (?, ?, ?, ?, ?)",
		channel, ts, user, threadTS, now.Unix())
	return err
}

// MessageInfo returns a remembered message.
func (s *Store) MessageInfo(ctx context.Context, channel, ts string) (user, threadTS string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT user_id, thread_ts FROM messages WHERE channel = ? AND ts = ?", channel, ts).
		Scan(&user, &threadTS)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return user, threadTS, err == nil, err
}

// JoinThread marks a thread Goose has replied in.
func (s *Store) JoinThread(ctx context.Context, channel, ts string, now time.Time) error {
	_, err := s.exec(ctx, `INSERT INTO threads (channel, ts, seen_at) VALUES (?, ?, ?)
		ON CONFLICT(channel, ts) DO UPDATE SET seen_at = excluded.seen_at`, channel, ts, now.Unix())
	return err
}

// InThread reports whether Goose has replied in the thread.
func (s *Store) InThread(ctx context.Context, channel, ts string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM threads WHERE channel = ? AND ts = ?", channel, ts).Scan(&n)
	return n > 0, err
}

// State reads a saved setting; "" when unset.
func (s *Store) State(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM state WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetState saves a setting.
func (s *Store) SetState(ctx context.Context, key, value string) error {
	_, err := s.exec(ctx, "INSERT INTO state (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

// Appeal is a member's objection to a ledger entry.
type Appeal struct {
	ID, LedgerID int64
	UserID       string
	Reason       string
}

// AddAppeal files an appeal. It returns id 0 if one is already open for the entry.
func (s *Store) AddAppeal(ctx context.Context, a Appeal, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO appeals (user_id, ledger_id, reason, created_at) VALUES (?, ?, ?, ?)",
		a.UserID, a.LedgerID, a.Reason, now.Unix())
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, err
	}
	return res.LastInsertId()
}

// OpenAppeals lists unresolved appeals.
func (s *Store) OpenAppeals(ctx context.Context) ([]Appeal, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, ledger_id, user_id, reason FROM appeals WHERE open = 1 ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Appeal
	for rows.Next() {
		var a Appeal
		if err := rows.Scan(&a.ID, &a.LedgerID, &a.UserID, &a.Reason); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ResolveAppeal closes an open appeal and returns who filed it.
func (s *Store) ResolveAppeal(ctx context.Context, id int64, note string) (user string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, "UPDATE appeals SET open = 0, note = ? WHERE id = ? AND open = 1 RETURNING user_id", note, id).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return user, err == nil, err
}

// Audit records an organizer action.
func (s *Store) Audit(ctx context.Context, actor, action, detail string, now time.Time) error {
	_, err := s.exec(ctx, "INSERT INTO audit (actor, action, detail, created_at) VALUES (?, ?, ?, ?)", actor, action, detail, now.Unix())
	return err
}

// UseVoice counts one model call against the member's hourly limit.
func (s *Store) UseVoice(ctx context.Context, user string, now time.Time, limit int) (bool, error) {
	if limit <= 0 {
		return false, nil
	}
	n, err := s.exec(ctx, `INSERT INTO voice_usage (user_id, hour, count) VALUES (?, ?, 1)
		ON CONFLICT(user_id, hour) DO UPDATE SET count = count + 1 WHERE count < ?`, user, now.Unix()/3600, limit)
	return n == 1, err
}

// Prune deletes short-lived bookkeeping. The ledger and audit log are kept.
func (s *Store) Prune(ctx context.Context, now time.Time) error {
	old := now.AddDate(0, 0, -90).Unix()
	for _, q := range []struct {
		sql string
		arg int64
	}{
		{"DELETE FROM messages WHERE seen_at < ?", old},
		{"DELETE FROM threads WHERE seen_at < ?", old},
		{"DELETE FROM voice_usage WHERE hour < ?", now.Unix()/3600 - 48},
	} {
		if _, err := s.exec(ctx, q.sql, q.arg); err != nil {
			return err
		}
	}
	return nil
}

// Backup writes one consistent copy per day into dir and keeps the newest ones.
func (s *Store) Backup(ctx context.Context, dir string, now time.Time, keep int) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	dest := filepath.Join(dir, "goose-"+now.UTC().Format("20060102")+".db")
	if _, err := os.Stat(dest); err == nil {
		return nil
	}
	// Write to a temporary name so a crash cannot leave a half backup in place.
	tmp := dest + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return err
	}
	all, err := filepath.Glob(filepath.Join(dir, "goose-????????.db"))
	if err != nil {
		return err
	}
	slices.Sort(all)
	for _, old := range all[:max(0, len(all)-keep)] {
		if err := os.Remove(old); err != nil {
			return err
		}
	}
	return nil
}
