package ledger

import (
	"database/sql"
	"fmt"
)

// Session is a ledger row.
type Session struct {
	SessionID     string
	Cwd           string
	RepoRoot      string
	WorktreeRoot  string
	IsWorktree    bool
	Branch        string
	Title         string
	UserTitle     string
	Goal          string
	LastMsg       string
	LastMsgAt     int64
	PRUrl         string
	SessionName   string
	State         string
	Status        string
	PID           int
	ProcStart     string
	LastBootAlive string
	FirstSeen     int64
	LastSeen      int64
	EndedAt       int64
	EndReason     string
	Origin        string
	Notes         string

	// Derived from GitHub for PRUrl; see SetPRByURL. Empty until checked.
	PRState     string // OPEN|MERGED|CLOSED|""
	PRReview    string // APPROVED|CHANGES_REQUESTED|REVIEW_REQUIRED|""
	PRDraft     bool
	PRCheckedAt int64 // unix ms of the last successful check; 0 = never

	// Derived workspace linkage; see SetFeature.
	Feature string
	Task    string

	// User-curated, from user_data. DoneAt is a timestamp because "when did I
	// finish this" is worth keeping; Archived is a bool because nothing reads
	// the archive time back.
	DoneAt   int64
	Archived bool
}

// DisplayTitle prefers a user-supplied name over the AI-generated one; the
// auto-derived registry name ("backend-agentic-experiment-89") is a last resort
// because it carries no information about the work.
func (s Session) DisplayTitle() string {
	switch {
	case s.UserTitle != "":
		return s.UserTitle
	case s.Title != "":
		return s.Title
	case s.SessionName != "":
		return s.SessionName
	default:
		return s.SessionID[:8]
	}
}

// Touch inserts or updates a session, preserving fields the caller left empty.
//
// COALESCE(NULLIF(?,”), col) is the workhorse: a hook that knows only the id
// and cwd must not blank out a title the transcript parser filled in earlier.
func (d *DB) Touch(s Session) error {
	now := NowMS()

	// A caller that does not know when the session was last active (e.g. the
	// transcript enricher, which only supplies title/goal) leaves LastSeen at
	// zero. Such a call must NOT advance last_seen — doing so resets every
	// row's age to "now" and destroys the staleness signal the whole
	// parked-work view depends on.
	//
	// So: seed a value for the INSERT, but pass the raw (possibly zero) value
	// into the ON CONFLICT branch, where MAX(0, existing) leaves it untouched.
	insertFirst, insertLast := s.FirstSeen, s.LastSeen
	if insertFirst == 0 {
		insertFirst = now
	}
	if insertLast == 0 {
		insertLast = now
	}

	_, err := d.sql.Exec(`
		INSERT INTO sessions (
			session_id, cwd, repo_root, worktree_root, is_worktree, git_branch,
			title, goal, last_msg, last_msg_at, pr_url, session_name, state, status,
			pid, proc_start, last_boot_alive, first_seen, last_seen, origin
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(session_id) DO UPDATE SET
			cwd             = COALESCE(NULLIF(excluded.cwd,''),             sessions.cwd),
			repo_root       = COALESCE(NULLIF(excluded.repo_root,''),       sessions.repo_root),
			worktree_root   = COALESCE(NULLIF(excluded.worktree_root,''),   sessions.worktree_root),
			-- Derived, never copied: only a caller that resolved BOTH roots knows
			-- anything about worktree-ness. Hooks, the transcript enricher and a
			-- scan skipping git for an already-resolved row all send false, and
			-- copying that blindly reset every worktree row to 0.
			is_worktree     = CASE WHEN excluded.repo_root != '' AND excluded.worktree_root != ''
			                       THEN excluded.worktree_root != excluded.repo_root
			                       ELSE sessions.is_worktree END,
			git_branch      = COALESCE(NULLIF(excluded.git_branch,''),      sessions.git_branch),
			title           = COALESCE(NULLIF(excluded.title,''),           sessions.title),
			goal            = COALESCE(NULLIF(excluded.goal,''),            sessions.goal),
			last_msg        = COALESCE(NULLIF(excluded.last_msg,''),        sessions.last_msg),
			-- The timestamp belongs to the text, so it moves only when the text
			-- does; a caller that knows neither must not blank the pair.
			last_msg_at     = CASE WHEN excluded.last_msg != ''
			                       THEN excluded.last_msg_at
			                       ELSE sessions.last_msg_at END,
			pr_url          = COALESCE(NULLIF(excluded.pr_url,''),          sessions.pr_url),
			-- GitHub's answer belongs to the URL it was asked about. A session
			-- that moves on to a new PR must be re-asked, not keep (say) MERGED
			-- from the old one — which, being terminal, is never re-checked.
			pr_state        = CASE WHEN excluded.pr_url != '' AND excluded.pr_url IS NOT sessions.pr_url
			                       THEN NULL ELSE sessions.pr_state END,
			pr_review       = CASE WHEN excluded.pr_url != '' AND excluded.pr_url IS NOT sessions.pr_url
			                       THEN NULL ELSE sessions.pr_review END,
			pr_draft        = CASE WHEN excluded.pr_url != '' AND excluded.pr_url IS NOT sessions.pr_url
			                       THEN 0 ELSE sessions.pr_draft END,
			pr_checked_at   = CASE WHEN excluded.pr_url != '' AND excluded.pr_url IS NOT sessions.pr_url
			                       THEN NULL ELSE sessions.pr_checked_at END,
			session_name    = COALESCE(NULLIF(excluded.session_name,''),    sessions.session_name),
			state           = excluded.state,
			status          = excluded.status,
			-- A hook knows no pid. Zeroing it would leave a live row that no
			-- liveness check can validate until the next scan.
			pid             = CASE WHEN excluded.pid > 0 THEN excluded.pid ELSE sessions.pid END,
			proc_start      = CASE WHEN excluded.pid > 0 THEN excluded.proc_start ELSE sessions.proc_start END,
			last_boot_alive = COALESCE(excluded.last_boot_alive, sessions.last_boot_alive),
			-- MAX(0, existing) is a no-op, so an unset LastSeen leaves age alone.
			last_seen       = MAX(?, sessions.last_seen),
			-- MIN() returns NULL if ANY argument is NULL, so guard explicitly
			-- rather than reaching for NULLIF here.
			first_seen      = CASE WHEN ? > 0
			                       THEN MIN(?, sessions.first_seen)
			                       ELSE sessions.first_seen END
	`,
		s.SessionID, s.Cwd, s.RepoRoot, s.WorktreeRoot, boolInt(s.IsWorktree), s.Branch,
		s.Title, s.Goal, s.LastMsg, s.LastMsgAt, s.PRUrl, s.SessionName, s.State, s.Status, s.PID, s.ProcStart,
		nullIfEmpty(s.LastBootAlive), insertFirst, insertLast, s.Origin,
		s.LastSeen, s.FirstSeen, s.FirstSeen,
	)
	return err
}

// nullIfEmpty maps "" to SQL NULL.
//
// Required for last_boot_alive, which has a foreign key to boots(boot_id):
// an empty string is a real value that matches no boot and fails the
// constraint, whereas NULL correctly means "no boot history for this row".
// Backfilled sessions depend on this — they must be NULL so they can never be
// mistaken for victims of a reboot.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// LogEvent appends to the audit trail.
func (d *DB) LogEvent(sessionID, bootID, kind, detail string) error {
	_, err := d.sql.Exec(
		`INSERT INTO events(session_id, boot_id, ts, kind, detail) VALUES(?,?,?,?,?)`,
		sessionID, bootID, NowMS(), kind, detail)
	return err
}

const selectCols = `
	s.session_id, s.cwd,
	COALESCE(s.repo_root,''), COALESCE(s.worktree_root,''), s.is_worktree,
	COALESCE(s.git_branch,''), COALESCE(s.title,''), COALESCE(u.user_title,''),
	COALESCE(s.goal,''), COALESCE(s.last_msg,''), COALESCE(s.last_msg_at,0),
	COALESCE(s.pr_url,''), COALESCE(s.session_name,''),
	s.state, COALESCE(s.status,''), COALESCE(s.pid,0), COALESCE(s.proc_start,''),
	COALESCE(s.last_boot_alive,''), s.first_seen, s.last_seen,
	COALESCE(s.ended_at,0), COALESCE(s.end_reason,''), s.origin, COALESCE(u.notes,''),
	COALESCE(s.pr_state,''), COALESCE(s.pr_review,''), COALESCE(s.pr_draft,0),
	COALESCE(s.pr_checked_at,0), COALESCE(s.feature,''), COALESCE(s.task,''),
	COALESCE(u.done_at,0), u.archived_at IS NOT NULL`

func scanRows(rows *sql.Rows) ([]Session, error) {
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var s Session
		var isWT, draft, archived int
		if err := rows.Scan(
			&s.SessionID, &s.Cwd, &s.RepoRoot, &s.WorktreeRoot, &isWT,
			&s.Branch, &s.Title, &s.UserTitle, &s.Goal, &s.LastMsg, &s.LastMsgAt,
			&s.PRUrl, &s.SessionName,
			&s.State, &s.Status, &s.PID, &s.ProcStart, &s.LastBootAlive,
			&s.FirstSeen, &s.LastSeen, &s.EndedAt, &s.EndReason, &s.Origin, &s.Notes,
			&s.PRState, &s.PRReview, &draft, &s.PRCheckedAt, &s.Feature, &s.Task,
			&s.DoneAt, &archived,
		); err != nil {
			return nil, err
		}
		s.IsWorktree = isWT == 1
		s.PRDraft = draft == 1
		s.Archived = archived == 1
		out = append(out, s)
	}
	return out, rows.Err()
}

// CrashSet returns the sessions killed by the most recent reboot: rows that
// were alive under a previous boot and never received a clean shutdown.
//
// This is the query the whole product exists to answer.
//
// "Most recent" is one boot, not every unclean boot on record: crashed rows
// persist until resumed or curated, so without the restriction a restore after
// today's reboot would also replay victims of resets weeks ago. The victim
// boot is the unclean one with the latest heartbeat (boots.last_seen), rather
// than by booted_at or first_seen — those are read from the clock at
// power-on, which on this class of machine can be wrong by months, whereas the
// heartbeat is written throughout the boot, long after the clock is corrected.
//
// The boot is chosen from the boots table, not from the crashed rows still
// on record: once the last crash's victims are resumed or curated they stop
// being crashed rows, and choosing among the rest would present an older
// crash's leftovers as lost to the last reboot.
func (d *DB) CrashSet() ([]Session, error) {
	boot, err := ReadBoot()
	if err != nil {
		return nil, err
	}
	rows, err := d.sql.Query(`
		SELECT `+selectCols+`
		  FROM sessions s LEFT JOIN user_data u USING(session_id)
		 WHERE s.state = 'crashed'
		   AND s.last_boot_alive = (
		         SELECT boot_id FROM boots
		          WHERE boot_id != ? AND ended_cleanly = 0
		          ORDER BY last_seen DESC LIMIT 1)
		   AND u.archived_at IS NULL
		   AND u.done_at IS NULL
		 ORDER BY s.last_seen DESC`, boot.ID)
	if err != nil {
		return nil, fmt.Errorf("crash set: %w", err)
	}
	return scanRows(rows)
}

// ListOpts selects sessions for ListWith.
type ListOpts struct {
	// State filters on lifecycle state; "" = all. The user-curated states
	// "done" and "archived" live in user_data rather than sessions.state, so
	// they are translated here instead of silently matching nothing.
	State string
	// IncludeArchived keeps archived sessions in the result. Implied by
	// State == "archived".
	IncludeArchived bool
	// Limit caps the row count; 0 = no limit.
	Limit int
}

// ListWith returns sessions matching o, most recently active first.
//
// There is no default cap. A silent limit is how "my session is gone" bugs are
// born: the row exists, it is just the 501st, and nothing on screen says so.
// A few thousand rows is a few hundred KB — cheaper than the confusion.
func (d *DB) ListWith(o ListOpts) ([]Session, error) {
	q := `SELECT ` + selectCols + `
	        FROM sessions s LEFT JOIN user_data u USING(session_id)
	       WHERE 1=1`
	var args []any
	switch o.State {
	case "":
	case "archived":
		q += ` AND u.archived_at IS NOT NULL`
	case "done":
		q += ` AND u.done_at IS NOT NULL`
	default:
		q += ` AND s.state = ?`
		args = append(args, o.State)
	}
	if !o.IncludeArchived && o.State != "archived" {
		q += ` AND u.archived_at IS NULL`
	}
	q += ` ORDER BY s.last_seen DESC`
	if o.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, o.Limit)
	}

	rows, err := d.sql.Query(q, args...)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

// List returns unarchived sessions filtered by state, newest first. Empty
// state = all; limit <= 0 = no limit. Kept for existing callers; new code
// should use ListWith.
func (d *DB) List(state string, limit int) ([]Session, error) {
	if limit < 0 {
		limit = 0
	}
	return d.ListWith(ListOpts{State: state, Limit: limit})
}

// Get fetches one session by id.
func (d *DB) Get(id string) (Session, error) {
	rows, err := d.sql.Query(`SELECT `+selectCols+`
		FROM sessions s LEFT JOIN user_data u USING(session_id)
		WHERE s.session_id = ?`, id)
	if err != nil {
		return Session{}, err
	}
	list, err := scanRows(rows)
	if err != nil {
		return Session{}, err
	}
	if len(list) == 0 {
		return Session{}, sql.ErrNoRows
	}
	return list[0], nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
