package ledger

import (
	"path/filepath"
	"testing"
)

func openTemp(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func version(t *testing.T, db *DB) int {
	t.Helper()
	var v int
	if err := db.sql.QueryRow(
		`SELECT value FROM schema_meta WHERE key='version'`).Scan(&v); err != nil {
		t.Fatalf("read version: %v", err)
	}
	return v
}

// A fresh database must land on the newest schema, not on v1 with the
// migrations skipped.
func TestFreshDatabaseIsFullyMigrated(t *testing.T) {
	db := openTemp(t)
	if got := version(t, db); got != schemaLatest {
		t.Fatalf("version = %d, want %d", got, schemaLatest)
	}
	// Touch exercises every column the current code writes; a column added by a
	// migration that never ran would surface here and nowhere else.
	if err := db.Touch(Session{
		SessionID: "s1", Cwd: "/repo", State: "live", Origin: "test",
		LastMsg: "hello", LastMsgAt: 42,
	}); err != nil {
		t.Fatalf("touch: %v", err)
	}
	got, err := db.Get("s1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.LastMsg != "hello" {
		t.Errorf("LastMsg = %q", got.LastMsg)
	}
}

// Migrations must be idempotent across reopens: every one of them runs against
// databases that already have some of its objects.
func TestReopenIsStable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	for i := 0; i < 3; i++ {
		db, err := Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		if got := version(t, db); got != schemaLatest {
			t.Fatalf("open %d: version = %d, want %d", i, got, schemaLatest)
		}
		db.Close()
	}
}

// The whole point of the migration list is to carry OLD databases forward. A
// database stamped with an earlier version must pick up every later migration,
// including ones added after it was created.
func TestOldDatabaseIsUpgraded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Rewind to v1 and strip what v2+ added, imitating a database created by an
	// older build. The columns cannot be dropped one by one on old SQLite, so
	// rebuild the cache table from its v1 shape.
	for _, stmt := range []string{
		`DROP TABLE transcript_cache`,
		`CREATE TABLE transcript_cache (
			path TEXT PRIMARY KEY, session_id TEXT, size INTEGER NOT NULL,
			mtime_ns INTEGER NOT NULL, inode INTEGER, parsed_at INTEGER NOT NULL,
			last_title TEXT, last_goal TEXT, last_goal_ts INTEGER, last_cwd TEXT,
			last_branch TEXT, last_pr_url TEXT,
			full_scan_done INTEGER NOT NULL DEFAULT 0)`,
		`UPDATE schema_meta SET value='1' WHERE key='version'`,
	} {
		if _, err := db.sql.Exec(stmt); err != nil {
			t.Fatalf("rewind: %v", err)
		}
	}
	db.Close()

	db2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	if got := version(t, db2); got != schemaLatest {
		t.Fatalf("version = %d, want %d", got, schemaLatest)
	}
	var n int
	if err := db2.sql.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('transcript_cache')
		  WHERE name IN ('last_msg','last_msg_ts','parser_version')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("upgraded cache table has %d of 3 new columns", n)
	}
}

// Every cached transcript row carries the version of the parser that wrote it,
// so a parser change can invalidate them. Rows predating the column default to
// 0, which must never collide with a real version — otherwise the databases
// that most need re-reading are exactly the ones that skip it.
func TestParserVersionDefaultIsNotAReadVersion(t *testing.T) {
	db := openTemp(t)
	if _, err := db.sql.Exec(`
		INSERT INTO transcript_cache(path, size, mtime_ns, parsed_at)
		VALUES('/x.jsonl', 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	var pv int
	if err := db.sql.QueryRow(
		`SELECT parser_version FROM transcript_cache WHERE path='/x.jsonl'`).Scan(&pv); err != nil {
		t.Fatal(err)
	}
	if pv != 0 {
		t.Errorf("parser_version default = %d, want 0", pv)
	}
}

// A v3 database — the shape every existing install has — must pick up v4's
// columns and tables without losing rows, and must shed the never-populated
// sessions_fts in favour of the prompt index.
func TestV3DatabaseUpgradesToV4(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Touch(Session{SessionID: "keep", Cwd: "/r", State: "ended", Origin: "test"}); err != nil {
		t.Fatal(err)
	}
	// Rewind to v3: strip everything v4 added and restore the v1 FTS table.
	for _, stmt := range []string{
		`DROP TABLE prompts_fts`,
		`DROP TABLE prompts`,
		`DROP TABLE prompt_watermark`,
		`DROP INDEX idx_sessions_pr`,
		`ALTER TABLE sessions DROP COLUMN pr_state`,
		`ALTER TABLE sessions DROP COLUMN pr_review`,
		`ALTER TABLE sessions DROP COLUMN pr_draft`,
		`ALTER TABLE sessions DROP COLUMN pr_checked_at`,
		`ALTER TABLE sessions DROP COLUMN feature`,
		`ALTER TABLE sessions DROP COLUMN task`,
		`ALTER TABLE user_data DROP COLUMN done_at`,
		`INSERT INTO user_data(session_id, user_title, notes) VALUES('keep','mine','n')`,
		`CREATE VIRTUAL TABLE sessions_fts USING fts5(session_id UNINDEXED, title, content='')`,
		`UPDATE schema_meta SET value='3' WHERE key='version'`,
	} {
		if _, err := db.sql.Exec(stmt); err != nil {
			t.Fatalf("rewind %q: %v", stmt, err)
		}
	}
	db.Close()

	db2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	if got := version(t, db2); got != schemaLatest {
		t.Fatalf("version = %d, want %d", got, schemaLatest)
	}

	count := func(q string) int {
		t.Helper()
		var n int
		if err := db2.sql.QueryRow(q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	if n := count(`SELECT COUNT(*) FROM pragma_table_info('sessions')
		WHERE name IN ('pr_state','pr_review','pr_draft','pr_checked_at','feature','task')`); n != 6 {
		t.Errorf("sessions has %d of 6 new columns", n)
	}
	if n := count(`SELECT COUNT(*) FROM pragma_table_info('user_data') WHERE name='done_at'`); n != 1 {
		t.Error("user_data.done_at missing")
	}
	if n := count(`SELECT COUNT(*) FROM sqlite_master
		WHERE name IN ('prompts','prompt_watermark','prompts_fts')`); n != 3 {
		t.Errorf("found %d of 3 prompt tables", n)
	}
	if n := count(`SELECT COUNT(*) FROM sqlite_master WHERE name='sessions_fts'`); n != 0 {
		t.Error("sessions_fts should have been dropped")
	}
	if !db2.HasFTS {
		t.Error("HasFTS = false on a build that has FTS5")
	}

	// Pre-existing rows survive, and the new columns read back as zero values.
	got, err := db2.Get("keep")
	if err != nil {
		t.Fatal(err)
	}
	if got.UserTitle != "mine" || got.Notes != "n" || got.PRDraft || got.DoneAt != 0 || got.Archived {
		t.Errorf("upgraded row = %+v", got)
	}
}
