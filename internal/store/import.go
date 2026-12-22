package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Thermo-flux/goose/internal/pond"
)

// ImportResult counts what was copied from the Python bot's database.
type ImportResult struct{ Members, Entries, Appeals int }

// Import copies members, the crumbs ledger and open appeals from the Python
// bot's database, which is opened read-only. Ledger IDs are preserved. The
// target must be empty, so a second run cannot double anyone's crumbs.
func (s *Store) Import(ctx context.Context, oldPath string) (ImportResult, error) {
	var res ImportResult
	if _, err := os.Stat(oldPath); err != nil {
		return res, err
	}
	var existing int
	if err := s.db.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM ledger) + (SELECT COUNT(*) FROM members)").Scan(&existing); err != nil {
		return res, err
	}
	if existing > 0 {
		return res, errors.New("the new database already has data; import only into an empty one")
	}

	old, err := sql.Open("sqlite", "file:"+oldPath+"?mode=ro")
	if err != nil {
		return res, err
	}
	defer old.Close()

	err = s.tx(ctx, func(tx *sql.Tx) error {
		each := func(query string, f func(*sql.Rows) error) error {
			rows, err := old.QueryContext(ctx, query)
			if err != nil {
				return fmt.Errorf("read old database: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				if err := f(rows); err != nil {
					return err
				}
			}
			return rows.Err()
		}

		err := each("SELECT user_id, opted_in, privacy_show, quiet FROM users", func(r *sql.Rows) error {
			var m Member
			if err := r.Scan(&m.ID, &m.OptedIn, &m.Public, &m.Quiet); err != nil {
				return err
			}
			res.Members++
			_, err := tx.ExecContext(ctx, "INSERT INTO members (user_id, opted_in, public, quiet) VALUES (?, ?, ?, ?)",
				m.ID, m.OptedIn, m.Public, m.Quiet)
			return err
		})
		if err != nil {
			return err
		}

		err = each(`SELECT id, user_id, kind, week_key, day_key, message_ts, ref, voided, void_reason, source_ts
			FROM crumbs_ledger ORDER BY id`, func(r *sql.Rows) error {
			var id int64
			var user, kind, week, day, ts, ref, voidReason string
			var voided bool
			var at float64
			if err := r.Scan(&id, &user, &kind, &week, &day, &ts, &ref, &voided, &voidReason, &at); err != nil {
				return err
			}
			// The old "ref" holds the reactor for reactions and a note for stars.
			actor, reason := ref, ""
			if k := pond.Kind(kind); k != pond.Message && k != pond.Thanks && k != pond.Helpful {
				actor, reason, ts = "", ref, ""
			}
			// The old bot could count one reaction twice; keep duplicates revoked.
			if !voided && ts != "" {
				var n int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger
					WHERE voided = 0 AND kind = ? AND user_id = ? AND message_ts = ? AND actor = ?`,
					kind, user, ts, actor).Scan(&n); err != nil {
					return err
				}
				if n > 0 {
					voided, voidReason = true, "duplicate found during import"
				}
			}
			res.Entries++
			_, err := tx.ExecContext(ctx, `INSERT INTO ledger
				(id, user_id, kind, week, day, message_ts, actor, reason, voided, void_reason, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, user, kind, week, day, ts, actor, reason, voided, voidReason, int64(at))
			return err
		})
		if err != nil {
			return err
		}

		// A paused or frozen bot must not come back switched on. The old bot
		// stored voice on/off; this one stores "muted".
		err = each(`SELECT CASE key WHEN 'voice_enabled' THEN 'muted' ELSE key END,
			CASE key WHEN 'voice_enabled' THEN CASE value WHEN '1' THEN '0' ELSE '1' END ELSE value END
			FROM bot_state WHERE key IN ('paused', 'frozen', 'voice_enabled')`, func(r *sql.Rows) error {
			var key, value string
			if err := r.Scan(&key, &value); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO state (key, value) VALUES (?, ?)", key, value)
			return err
		})
		if err != nil {
			return err
		}

		return each("SELECT id, user_id, ledger_event_id, reason FROM appeals WHERE status = 'open' ORDER BY id", func(r *sql.Rows) error {
			var a Appeal
			if err := r.Scan(&a.ID, &a.UserID, &a.LedgerID, &a.Reason); err != nil {
				return err
			}
			ins, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO appeals (id, user_id, ledger_id, reason, created_at) VALUES (?, ?, ?, ?, ?)",
				a.ID, a.UserID, a.LedgerID, a.Reason, time.Now().Unix())
			if err != nil {
				return err
			}
			n, err := ins.RowsAffected()
			res.Appeals += int(n)
			return err
		})
	})
	return res, err
}
