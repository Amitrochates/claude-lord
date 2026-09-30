package ledger

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// DB wraps the ledger database.
type DB struct {
	sql    *sql.DB
	HasFTS bool
	Path   string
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

func (d *DB) Close() error { return d.sql.Close() }
func (d *DB) SQL() *sql.DB { return d.sql }

func (d *DB) migrate() error {
	if err := d.migrateTables(); err != nil {
		return err
	}
	// After the numbered migrations, because the prompt index is defined over
	// a table that v4 creates.
	d.HasFTS = d.setupFTS()
	return nil
}

// setupFTS creates the optional full-text index and reports whether it is
// usable. FTS5 is a compile-time option: degrade instead of failing.
func (d *DB) setupFTS() bool {
	var existed int
	_ = d.sql.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE name='prompts_fts'`).Scan(&existed)
	for _, stmt := range schemaFTS {
		if _, err := d.sql.Exec(stmt); err != nil {
			return false
		}
	}
	// A freshly created index over an already-populated prompts table (FTS5
	// arrived after the prompts did) would silently miss every existing row.
	// 'rebuild' re-reads the content table; on an empty table it is free.
	if existed == 0 {
		if _, err := d.sql.Exec(`INSERT INTO prompts_fts(prompts_fts) VALUES('rebuild')`); err != nil {
			return false
		}
	}
	return true
}

func (d *DB) migrateTables() error {
	if _, err := d.sql.Exec(schemaV1); err != nil {
		return fmt.Errorf("apply schema v1: %w", err)
	}
	var v string
	err := d.sql.QueryRow(`SELECT value FROM schema_meta WHERE key='version'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		v = "1"
		if _, err := d.sql.Exec(`INSERT INTO schema_meta(key,value) VALUES('version','1')`); err != nil {
			return err
		}
	case err != nil:
		return fmt.Errorf("read schema version: %w", err)
	}

	cur, err := strconv.Atoi(v)
	if err != nil || cur < 1 {
		return fmt.Errorf("unreadable schema version %q", v)
	}
	if cur > schemaLatest {
		// A newer build of the tool has touched this database. Every migration
		// is additive, so the columns we know about are still there — refusing
		// to start would be worse than carrying on.
		return nil
	}

	// Forward-only additive migrations. Never drop or rename a column; if a
	// field's meaning changes, add a new one.
	for ; cur < schemaLatest; cur++ {
		for _, stmt := range splitStatements(migrations[cur-1]) {
			// A column that already exists means someone ran a build that had
			// the migration before the version row caught up. That is a no-op,
			// not a failure — anything else is real and must surface.
			if _, err := d.sql.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
				return fmt.Errorf("migrate to v%d: %w", cur+1, err)
			}
		}
		if _, err := d.sql.Exec(
			`UPDATE schema_meta SET value=? WHERE key='version'`, strconv.Itoa(cur+1)); err != nil {
			return err
		}
	}
	return nil
}

// splitStatements breaks a migration into individual statements. SQLite's
// ALTER TABLE takes one action per statement, and the driver executes one
// statement per call, so a multi-ALTER migration cannot be sent as a block.
func splitStatements(s string) []string {
	var out []string
	for _, stmt := range strings.Split(s, ";") {
		if stmt = strings.TrimSpace(stmt); stmt != "" {
			out = append(out, stmt)
		}
	}
	return out
}

// NowMS is the ledger's time unit throughout: unix milliseconds.
func NowMS() int64 { return time.Now().UnixMilli() }
