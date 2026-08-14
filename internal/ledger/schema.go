package ledger

// Schema v1.
//
// Design note: this ledger is DERIVED STATE, not a source of truth. Everything
// except user-authored fields (user_title, notes, archived_at) can be
// regenerated from ~/.claude/history.jsonl plus the transcripts. That property
// is what makes every "Claude Code changed its on-disk format" risk survivable
// — worst case we drop the file and rebuild.
const schemaV1 = `
CREATE TABLE IF NOT EXISTS schema_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- One row per observed machine boot. This is the crash-detection spine: the
-- live registry deletes stale entries, so after a reboot nothing on disk says
-- what was running. Ledger rows still carry the PREVIOUS boot_id, and those
-- are by definition sessions that never got a clean shutdown.
CREATE TABLE IF NOT EXISTS boots (
  boot_id       TEXT PRIMARY KEY,   -- /proc/sys/kernel/random/boot_id
  booted_at     INTEGER NOT NULL,   -- /proc/stat btime, unix seconds
  first_seen    INTEGER NOT NULL,   -- ms, first write under this boot
  last_seen     INTEGER NOT NULL,   -- ms, heartbeat from any hook/scan
  ended_cleanly INTEGER NOT NULL DEFAULT 0
);

-- The ledger proper. One row per Claude Code sessionId, kept forever.
CREATE TABLE IF NOT EXISTS sessions (
  session_id      TEXT PRIMARY KEY,
  cwd             TEXT NOT NULL,    -- exact resume dir. NEVER derived from the
                                    -- project-dir slug, which is lossy.
  repo_root       TEXT,
  worktree_root   TEXT,
  is_worktree     INTEGER NOT NULL DEFAULT 0,
  git_branch      TEXT,

  title           TEXT,             -- last ai-title seen in the transcript
  user_title      TEXT,             -- user override; wins over title
  goal            TEXT,             -- last away_summary content
  goal_at         INTEGER,
  pr_url          TEXT,
  session_name    TEXT,             -- registry "name", e.g. claude-lord-78

  state           TEXT NOT NULL,    -- live|parked|crashed|ended|archived|done
  status          TEXT,             -- idle|busy, live registry only
  transcript_path TEXT,

  -- liveness identity. pid alone is not enough: PID reuse would silently
  -- resurrect dead sessions, so proc_start (/proc/<pid>/stat field 22) pins it.
  pid             INTEGER,
  proc_start      TEXT,
  last_boot_alive TEXT REFERENCES boots(boot_id),

  first_seen      INTEGER NOT NULL,
  last_seen       INTEGER NOT NULL,
  ended_at        INTEGER,
  end_reason      TEXT,             -- SessionEnd reason, or crash|vanished|shutdown
  source          TEXT,             -- SessionStart source: startup|resume|clear|...
  origin          TEXT NOT NULL,    -- hook|registry|history|transcript

  notes           TEXT,
  archived_at     INTEGER
);
CREATE INDEX IF NOT EXISTS idx_sessions_state ON sessions(state, last_seen DESC);
CREATE INDEX IF NOT EXISTS idx_sessions_repo  ON sessions(repo_root, worktree_root);
CREATE INDEX IF NOT EXISTS idx_sessions_boot  ON sessions(last_boot_alive);

-- Append-only audit trail. Cheap, and the only way to debug the ledger later.
CREATE TABLE IF NOT EXISTS events (
  id         INTEGER PRIMARY KEY,
  session_id TEXT NOT NULL,
  boot_id    TEXT,
  ts         INTEGER NOT NULL,
  kind       TEXT NOT NULL,
  detail     TEXT
);
CREATE INDEX IF NOT EXISTS idx_events_session ON events(session_id, ts DESC);

-- Byte-offset watermarks for incremental transcript parsing. Transcripts are
-- strictly append-only, so size is a monotonic version number; inode guards
-- the case where a file is replaced wholesale.
CREATE TABLE IF NOT EXISTS transcript_cache (
  path           TEXT PRIMARY KEY,
  session_id     TEXT,
  size           INTEGER NOT NULL,
  mtime_ns       INTEGER NOT NULL,
  inode          INTEGER,
  parsed_at      INTEGER NOT NULL,
  last_title     TEXT,
  last_goal      TEXT,
  last_goal_ts   INTEGER,
  last_cwd       TEXT,
  last_branch    TEXT,
  last_pr_url    TEXT,
  full_scan_done INTEGER NOT NULL DEFAULT 0
);

-- User-authored fields live here too, so ` + "`rebuild`" + ` can wipe and regenerate
-- everything else without destroying anything the user typed.
CREATE TABLE IF NOT EXISTS user_data (
  session_id  TEXT PRIMARY KEY,
  user_title  TEXT,
  notes       TEXT,
  archived_at INTEGER
);
`

// Schema v2: the last message the human typed, per session.
//
// The goal (away_summary) is written by the model and is missing on roughly a
// fifth of sessions; the last user message exists for essentially all of them
// and is usually more recent. Both are kept — they answer different questions.
//
// Written as ALTERs rather than folded into v1 so that databases created
// before this change get the columns too. Applying them to a fresh v1 database
// is the same work, so there is only one code path to be wrong about.
const schemaV2 = `
ALTER TABLE sessions         ADD COLUMN last_msg    TEXT;
ALTER TABLE sessions         ADD COLUMN last_msg_at INTEGER;
ALTER TABLE transcript_cache ADD COLUMN last_msg    TEXT;
ALTER TABLE transcript_cache ADD COLUMN last_msg_ts INTEGER;

-- Drop every watermark so the next scan re-reads all transcripts once and
-- fills the new columns. Without this, a session's message stays empty until
-- its transcript happens to grow again — which for finished work is never, and
-- finished work is exactly what this column exists to describe. The cache is
-- pure derived state, so discarding it costs one slow scan and nothing else.
DELETE FROM transcript_cache;
`

// Schema v3: record which parser produced each cached transcript row.
//
// v2 cleared the cache to force a re-read, which is the right idea but the
// wrong mechanism: a migration runs once per database, so it cannot help a
// database that was stamped v2 by a build predating the clear — and it does
// nothing for the NEXT parser change either. Every such change would need its
// own throwaway migration, and forgetting one is silent: rows keep their old
// values and no scan ever revisits them.
//
// Storing claudefs.ParserVersion alongside the watermark makes staleness a
// property the scanner can test on every row, so the recovery is automatic and
// the failure mode disappears. Existing rows default to 0, which matches no
// real version, so they are all re-read exactly once.
const schemaV3 = `
ALTER TABLE transcript_cache ADD COLUMN parser_version INTEGER NOT NULL DEFAULT 0;
`

// migrations[i] upgrades a database at version i+1 to version i+2. Append
// only; never edit an entry that has shipped — a database that already
// recorded a version will never run it again, so an edit reaches only the
// databases that did not need it.
var migrations = []string{schemaV2, schemaV3}

// schemaLatest is the version a freshly migrated database reports.
var schemaLatest = len(migrations) + 1

// FTS5 is optional: if the sqlite build lacks it, search degrades to LIKE
// rather than the whole tool failing to start.
const schemaFTS = `
CREATE VIRTUAL TABLE IF NOT EXISTS sessions_fts USING fts5(
  session_id UNINDEXED, title, goal, notes, git_branch, cwd,
  content='', tokenize='unicode61'
);
`
