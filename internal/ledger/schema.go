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

// Schema v4: curation, integrations, and a prompt index.
//
//   - pr_state / pr_review / pr_draft / pr_checked_at cache what GitHub says
//     about pr_url. They are derived and refreshed on a schedule; checked_at
//     (unix ms) is what lets the refresher skip URLs it looked at recently.
//   - feature / task link a session to the workspace and task it belongs to.
//     Also derived, written by whatever integration knows the mapping.
//   - user_data.done_at is the user saying "this work is finished". Distinct
//     from archived_at: done work is still worth seeing (it is the record of
//     what shipped); archived work is noise the user wants out of the list.
//   - prompts holds every human prompt from history.jsonl. The transcript
//     parser only keeps the LAST message, so "which session did I ask about
//     X in?" was unanswerable. prompt_watermark makes ingestion incremental.
//
// Both user_data and prompts are indexed by session_id, but prompts carries no
// foreign key: history.jsonl routinely mentions sessions the ledger has never
// seen (e.g. before backfill), and a prompt is worth keeping regardless.
const schemaV4 = `
ALTER TABLE sessions  ADD COLUMN pr_state      TEXT;
ALTER TABLE sessions  ADD COLUMN pr_review     TEXT;
ALTER TABLE sessions  ADD COLUMN pr_draft      INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions  ADD COLUMN pr_checked_at INTEGER;
ALTER TABLE sessions  ADD COLUMN feature       TEXT;
ALTER TABLE sessions  ADD COLUMN task          TEXT;
ALTER TABLE user_data ADD COLUMN done_at       INTEGER;

CREATE INDEX IF NOT EXISTS idx_sessions_pr ON sessions(pr_url);

CREATE TABLE IF NOT EXISTS prompts (
  id         INTEGER PRIMARY KEY,   -- doubles as the FTS rowid
  session_id TEXT    NOT NULL,
  ts         INTEGER NOT NULL,      -- unix ms, from history.jsonl
  text       TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_prompts_session ON prompts(session_id, ts);

-- A single row: the prompt index mirrors exactly one file. If the path, inode
-- or size says the file is not the one we were reading, the index is dropped
-- and rebuilt from byte 0 — cheaper than reasoning about partial overlap.
CREATE TABLE IF NOT EXISTS prompt_watermark (
  id         INTEGER PRIMARY KEY CHECK (id = 1),
  path       TEXT    NOT NULL,
  inode      INTEGER NOT NULL,
  size       INTEGER NOT NULL,      -- file size at last read (shrink detection)
  read_to    INTEGER NOT NULL,      -- byte just past the last complete line
  indexed_at INTEGER NOT NULL
);
`

// migrations[i] upgrades a database at version i+1 to version i+2. Append
// only; never edit an entry that has shipped — a database that already
// recorded a version will never run it again, so an edit reaches only the
// databases that did not need it.
var migrations = []string{schemaV2, schemaV3, schemaV4}

// schemaLatest is the version a freshly migrated database reports.
var schemaLatest = len(migrations) + 1

// FTS5 is optional: if the sqlite build lacks it, search degrades to LIKE
// rather than the whole tool failing to start. That is why none of this lives
// in a numbered migration — a migration failure is fatal, and a missing
// compile-time module must not be. It runs, idempotently, on every open.
//
// sessions_fts (v1) is dropped here. It was contentless and nothing ever wrote
// to it, and it never should: session fields are a few hundred short rows that
// the caller already holds in memory, so substring matching in Go is instant
// and cannot drift out of sync with every Touch. The corpus that genuinely
// needs an index is the prompt history — thousands of rows, megabytes of text.
// Dropping a table that holds no data loses nothing, which is why this is the
// one sanctioned exception to "never drop".
//
// prompts_fts is an EXTERNAL-content table over prompts: the text is stored
// once, and IndexPrompts writes both tables in the same transaction. No
// triggers, deliberately — a trigger referencing prompts_fts would make every
// prompt insert fail on a build without FTS5 opening a database made by one
// with it.
var schemaFTS = []string{
	`DROP TABLE IF EXISTS sessions_fts`,
	`CREATE VIRTUAL TABLE IF NOT EXISTS prompts_fts USING fts5(
	   text, content='prompts', content_rowid='id', tokenize='unicode61'
	 )`,
}
