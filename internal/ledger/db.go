package ledger

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// DB wraps the ledger database.
type DB struct {
	sql     *sql.DB
	HasFTS  bool
	Path    string
}

// DefaultPath returns ~/.local/state/claude-lord/ledger.db, honouring XDG.
func DefaultPath() string {
	if p := os.Getenv("CLAUDE_LORD_DB"); p != "" {
		return p
	}
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "claude-lord.db"
		}
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "claude-lord", "ledger.db")
}

// Open opens (creating if needed) the ledger and applies migrations.
//
// synchronous=NORMAL under WAL can lose the last few committed transactions in
// a power loss but cannot corrupt the database. That is the right trade when
// the alternative is an fsync on the hot path of every Claude Code turn.
func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}

	// busy_timeout in the DSN so it applies to the very first connection too —
	// five to seven hooks can fire simultaneously and must queue, not error.
	dsn := path + "?_pragma=busy_timeout(3000)&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)"

	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open ledger: %w", err)
	}
	// Serialise our own access; SQLite handles cross-process locking itself.
	sdb.SetMaxOpenConns(1)

	db := &DB{sql: sdb, Path: path}
	if err := db.migrate(); err != nil {
		sdb.Close()
		return nil, err
	}
	return db, nil
}

func (d *DB) Close() error   { return d.sql.Close() }
func (d *DB) SQL() *sql.DB   { return d.sql }

func (d *DB) migrate() error {
	if _, err := d.sql.Exec(schemaV1); err != nil {
		return fmt.Errorf("apply schema v1: %w", err)
	}
	// FTS5 is a compile-time option. Degrade instead of failing.
	if _, err := d.sql.Exec(schemaFTS); err == nil {
		d.HasFTS = true
	}

	var v string
	err := d.sql.QueryRow(`SELECT value FROM schema_meta WHERE key='version'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = d.sql.Exec(`INSERT INTO schema_meta(key,value) VALUES('version','1')`)
		return err
	case err != nil:
		return fmt.Errorf("read schema version: %w", err)
	}
	// Forward-only additive migrations go here as versions accrue. Never drop
	// or rename a column; if a field's meaning changes, add a new one.
	return nil
}

// NowMS is the ledger's time unit throughout: unix milliseconds.
func NowMS() int64 { return time.Now().UnixMilli() }
