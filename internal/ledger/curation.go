package ledger

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// User curation: everything here writes to user_data and nowhere else.
//
// user_data is the one table `rebuild` must never wipe — it holds the only
// facts the ledger cannot regenerate from Claude Code's files. Keeping every
// user write on this side of the line is what keeps that promise cheap: the
// rest of the database stays disposable.
//
// Every change is also appended to events. A rename or an accidental bulk
// archive is otherwise untraceable, and the audit trail costs one row.

// ErrNotFound is returned when a session id (or prefix) matches no session.
var ErrNotFound = errors.New("no such session")

// ErrAmbiguous is returned when a prefix matches more than one session.
var ErrAmbiguous = errors.New("ambiguous session id prefix")

// execer is the subset of *sql.DB and *sql.Tx the helpers below need.
//
// It exists because the pool is capped at one connection: calling d.sql while
// a transaction holds that connection waits forever. Anything that writes
// inside a transaction must write through the transaction.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

// ResolveID expands a unique session-id prefix to the full id. An exact match
// always wins, so a full id resolves even if it happens to prefix another.
func (d *DB) ResolveID(prefix string) (string, error) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return "", fmt.Errorf("%w: empty id", ErrNotFound)
	}
	// LIKE treats % and _ as wildcards; ids are uuids, so an input containing
	// them is a typo that must not match everything.
	if strings.ContainsAny(prefix, `%_\`) {
		return "", fmt.Errorf("%w: %q", ErrNotFound, prefix)
	}
	rows, err := d.sql.Query(
		`SELECT session_id FROM sessions WHERE session_id LIKE ? || '%' ORDER BY session_id LIMIT 3`,
		prefix)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		if id == prefix {
			return id, nil
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("%w: %q", ErrNotFound, prefix)
	case 1:
		return ids[0], nil
	default:
		return "", fmt.Errorf("%w: %q matches %s, ...", ErrAmbiguous, prefix, strings.Join(ids[:2], ", "))
	}
}

// SetUserTitle overrides the displayed title. "" clears the override so the
// AI title shows again.
func (d *DB) SetUserTitle(id, title string) error {
	return d.setText(id, "user_title", "rename", strings.TrimSpace(title))
}

// SetNote replaces the free-form note. "" clears it.
func (d *DB) SetNote(id, note string) error {
	return d.setText(id, "notes", "note", strings.TrimSpace(note))
}

// setText upserts one text column of user_data. col is always a literal from
// this file, never user input.
func (d *DB) setText(id, col, kind, val string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireSession(tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		INSERT INTO user_data(session_id, `+col+`) VALUES(?, ?)
		ON CONFLICT(session_id) DO UPDATE SET `+col+` = excluded.`+col,
		id, nullIfEmpty(val)); err != nil {
		return fmt.Errorf("set %s: %w", col, err)
	}
	detail := val
	if detail == "" {
		detail = "(cleared)"
	}
	if err := logEvent(tx, id, kind, detail); err != nil {
		return err
	}
	return tx.Commit()
}

// SetArchived archives or unarchives sessions. Archived sessions drop out of
// the default listing (see ListOpts.IncludeArchived).
func (d *DB) SetArchived(ids []string, archived bool) error {
	return d.setFlag(ids, "archived_at", "archive", "unarchive", archived)
}

// SetDone marks sessions finished, or not.
func (d *DB) SetDone(ids []string, done bool) error {
	return d.setFlag(ids, "done_at", "done", "undone", done)
}

// setFlag sets or clears a timestamp column of user_data for every id, all or
// nothing: a bulk action that half-applies leaves the user unable to tell
// which rows it reached.
//
// Setting an already-set flag keeps the original timestamp — "done since
// Tuesday" must not become "done since now" because the key was pressed twice.
func (d *DB) setFlag(ids []string, col, onKind, offKind string, on bool) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := NowMS()
	for _, id := range ids {
		if err := requireSession(tx, id); err != nil {
			return err
		}
		var q string
		var args []any
		if on {
			q = `INSERT INTO user_data(session_id, ` + col + `) VALUES(?, ?)
			     ON CONFLICT(session_id) DO UPDATE SET ` + col + ` = COALESCE(` + col + `, excluded.` + col + `)`
			args = []any{id, now}
		} else {
			q = `UPDATE user_data SET ` + col + ` = NULL WHERE session_id = ?`
			args = []any{id}
		}
		if _, err := tx.Exec(q, args...); err != nil {
			return fmt.Errorf("set %s: %w", col, err)
		}
		kind := offKind
		if on {
			kind = onKind
		}
		if err := logEvent(tx, id, kind, ""); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// requireSession fails for ids the ledger does not know. user_data has no
// foreign key, so without this a typo would silently create an orphan row.
func requireSession(ex execer, id string) error {
	var one int
	err := ex.QueryRow(`SELECT 1 FROM sessions WHERE session_id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return err
}

// logEvent is LogEvent for use inside a transaction. The boot id is best
// effort: an audit row without one is still worth more than a failed write.
func logEvent(ex execer, sessionID, kind, detail string) error {
	boot, _ := ReadBoot()
	_, err := ex.Exec(
		`INSERT INTO events(session_id, boot_id, ts, kind, detail) VALUES(?,?,?,?,?)`,
		sessionID, nullIfEmpty(boot.ID), NowMS(), kind, detail)
	return err
}
