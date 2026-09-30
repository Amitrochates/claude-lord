package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Amitrochates/claude-lord/internal/claudefs"
	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/repo"
)

// cmdScan reconciles the ledger against reality. Run every 60s by a systemd
// user timer.
//
// This must exist even if hooks were perfectly reliable: hooks only fire for
// sessions started after installation, SessionEnd cannot fire on SIGKILL, and
// a session that dies between turns produces no event at all. The scan is the
// only thing that notices.
func cmdScan(verbose bool) int {
	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "open ledger:", err)
		return 1
	}
	defer db.Close()

	boot, crashed, err := db.EnsureBoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "boot check:", err)
		return 1
	}
	// EnsureBoot settles leftovers only on the first sighting of a boot; this
	// catches anything that pass missed (see SettleStaleBoots for how that
	// happened) and costs one indexed SELECT when there is nothing to do.
	if n, err := db.SettleStaleBoots(boot.ID); err != nil {
		fmt.Fprintln(os.Stderr, "settle stale boots:", err)
	} else {
		crashed += n
	}
	if crashed > 0 {
		fmt.Printf("detected reboot: %d session(s) marked crashed\n", crashed)
	}

	ignore := ledger.IgnorePrefixes()
	drainSpool(db, ignore)

	live, err := claudefs.LiveSessions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "read registry:", err)
		return 1
	}

	liveIDs := make(map[string]bool, len(live))
	for _, ls := range live {
		liveIDs[ls.SessionID] = true

		s := ledger.Session{
			SessionID:     ls.SessionID,
			Cwd:           ls.Cwd,
			SessionName:   ls.Name,
			State:         "live",
			Status:        ls.Status,
			PID:           ls.PID,
			ProcStart:     ls.ProcStart,
			LastBootAlive: boot.ID,
			Origin:        "registry",
		}
		if ls.StartedAt > 0 {
			s.FirstSeen = ls.StartedAt
		}
		if ledger.IsEphemeral(ls.Cwd, ignore) {
			// A throwaway session is never user-facing, not even while it runs.
			// Recorded (so the row exists for MarkEphemeral to label) but
			// already ended, and no git forks spent on a scratch directory.
			s.State, s.Status = "ended", ""
			if err := db.Touch(s); err != nil && verbose {
				fmt.Fprintln(os.Stderr, "touch:", err)
			}
			continue
		}
		// Git resolution costs three forks, so only do it for rows that lack it.
		if existing, err := db.Get(ls.SessionID); err != nil || existing.RepoRoot == "" {
			ri := repo.Resolve(ls.Cwd)
			s.RepoRoot, s.WorktreeRoot = ri.RepoRoot, ri.WorktreeRoot
			s.IsWorktree, s.Branch = ri.IsWorktree, ri.Branch
		} else {
			// Branch drifts; refresh it for live rows only (a handful, not hundreds).
			if ri := repo.Resolve(ls.Cwd); ri.Exists {
				s.Branch = ri.Branch
			}
		}
		if err := db.Touch(s); err != nil && verbose {
			fmt.Fprintln(os.Stderr, "touch:", err)
		}
	}

	// Sessions we believed were live under THIS boot but are no longer in the
	// registry died while the machine stayed up — not reboot victims.
	vanished, err := markVanished(db, boot.ID, liveIDs)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mark vanished:", err)
	}

	// Idempotent repairs of derived state: both are no-op writes once clean.
	if _, err := db.MarkEphemeral(ignore); err != nil {
		fmt.Fprintln(os.Stderr, "mark ephemeral:", err)
	}
	if _, err := db.RepairWorktreeFlags(); err != nil {
		fmt.Fprintln(os.Stderr, "repair is_worktree:", err)
	}

	// Refresh title/goal for anything whose transcript grew.
	updated := refreshTranscripts(db, verbose)

	indexPrompts(db, verbose)
	mapFeatures(db, verbose)
	refreshPRs(db, verbose)

	if verbose || crashed > 0 || vanished > 0 {
		fmt.Printf("boot=%s live=%d vanished=%d transcripts_updated=%d\n",
			boot.ID[:8], len(live), vanished, updated)
	}
	return 0
}

// markVanished ends every row the ledger believes is running but the registry
// no longer vouches for. liveIDs holds only entries whose pid AND procStart
// validated, so a registry file left behind by a killed process — or a pid
// since reused by something else — demotes its row exactly like a missing one.
//
// A 'live' row with no boot at all is in scope too: backfill writes such rows
// for sessions it saw running, without a boot, and the boot-scoped query below
// could never reach them — they stayed live forever. (Parked rows without a
// boot are history, not claims of liveness, and are left alone.) Rows under an
// older boot are SettleStaleBoots' job, not this one's: their verdict depends
// on how that boot ended.
func markVanished(db *ledger.DB, bootID string, liveIDs map[string]bool) (int, error) {
	rows, err := db.SQL().Query(
		`SELECT session_id FROM sessions
		  WHERE (state IN ('live','parked') AND last_boot_alive=?)
		     OR (state = 'live' AND last_boot_alive IS NULL)`,
		bootID)
	if err != nil {
		return 0, err
	}
	var stale []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		if !liveIDs[id] {
			stale = append(stale, id)
		}
	}
	rows.Close()

	for _, id := range stale {
		if _, err := db.SQL().Exec(
			`UPDATE sessions SET state='ended', end_reason='vanished', ended_at=?, status=NULL
			  WHERE session_id=?`, ledger.NowMS(), id); err != nil {
			return 0, err
		}
		_ = db.LogEvent(id, bootID, "scan_gone", "not in registry")
	}
	return len(stale), nil
}

// refreshTranscripts re-reads only transcripts whose (size, mtime) watermark
// moved. Transcripts are append-only, so size is a monotonic version number.
func refreshTranscripts(db *ledger.DB, verbose bool) int {
	paths, err := claudefs.ListTranscripts()
	if err != nil {
		return 0
	}

	updated := 0
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}

		// A cache hit needs both halves: the file has not changed AND the row
		// was written by the parser we are running now. The watermark alone
		// would pin finished sessions to whatever an older parser understood,
		// since a transcript nobody is appending to never invalidates itself.
		var cachedSize, cachedMtime, cachedParser int64
		err = db.SQL().QueryRow(
			`SELECT size, mtime_ns, parser_version FROM transcript_cache WHERE path=?`, p,
		).Scan(&cachedSize, &cachedMtime, &cachedParser)
		if err == nil && cachedSize == st.Size() && cachedMtime == st.ModTime().UnixNano() &&
			cachedParser == claudefs.ParserVersion {
			continue // unchanged — the common path, and we never open the file
		}

		info, err := claudefs.ParseTail(p)
		if err != nil {
			continue
		}
		if _, err := db.SQL().Exec(`
			INSERT INTO transcript_cache
				(path, session_id, size, mtime_ns, inode, parsed_at,
				 last_title, last_goal, last_goal_ts, last_msg, last_msg_ts,
				 last_cwd, last_branch, last_pr_url, full_scan_done, parser_version)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(path) DO UPDATE SET
				size=excluded.size, mtime_ns=excluded.mtime_ns, inode=excluded.inode,
				parsed_at=excluded.parsed_at, last_title=excluded.last_title,
				last_goal=excluded.last_goal, last_goal_ts=excluded.last_goal_ts,
				last_msg=excluded.last_msg, last_msg_ts=excluded.last_msg_ts,
				last_cwd=excluded.last_cwd, last_branch=excluded.last_branch,
				last_pr_url=excluded.last_pr_url, full_scan_done=excluded.full_scan_done,
				parser_version=excluded.parser_version`,
			p, info.SessionID, info.Size, info.MtimeNS, info.Inode, ledger.NowMS(),
			info.Title, info.Goal, info.GoalAt, info.LastMsg, info.LastMsgAt,
			info.Cwd, info.Branch, info.PRUrl,
			boolToInt(info.Complete), claudefs.ParserVersion,
		); err != nil && verbose {
			fmt.Fprintln(os.Stderr, "cache:", err)
		}

		_ = enrichSession(db, p, info)
		markResumed(db, info.SessionID, info.LastMsgAt)
		updated++
	}
	return updated
}

// enrichSession copies what a transcript says onto the session's row.
func enrichSession(db *ledger.DB, p string, info claudefs.TranscriptInfo) error {
	// Only enrich sessions we already track; do not invent rows here
	// (backfill owns that, and it sets last_boot_alive correctly).
	_, err := db.SQL().Exec(`
		UPDATE sessions SET
			title       = COALESCE(NULLIF(?,''), title),
			goal        = COALESCE(NULLIF(?,''), goal),
			goal_at     = CASE WHEN ?>0 THEN ? ELSE goal_at END,
			last_msg    = COALESCE(NULLIF(?,''), last_msg),
			last_msg_at = CASE WHEN ?>0 THEN ? ELSE last_msg_at END,
			pr_url      = COALESCE(NULLIF(?8,''), pr_url),
			git_branch  = COALESCE(NULLIF(?,''), git_branch),
			transcript_path = ?,
			-- A new PR drops the old one's GitHub state; see Touch.
			pr_state      = CASE WHEN ?8 != '' AND ?8 IS NOT pr_url THEN NULL ELSE pr_state END,
			pr_review     = CASE WHEN ?8 != '' AND ?8 IS NOT pr_url THEN NULL ELSE pr_review END,
			pr_draft      = CASE WHEN ?8 != '' AND ?8 IS NOT pr_url THEN 0 ELSE pr_draft END,
			pr_checked_at = CASE WHEN ?8 != '' AND ?8 IS NOT pr_url THEN NULL ELSE pr_checked_at END
		WHERE session_id = ?`,
		info.Title, info.Goal, info.GoalAt, info.GoalAt,
		info.LastMsg, info.LastMsgAt, info.LastMsgAt, info.PRUrl,
		info.Branch, p, info.SessionID)
	return err
}

// resumeGrace separates "typed just before the crash" from "typed after it".
// A crashed row's ended_at is its boot's last heartbeat, which can trail the
// real moment of death by up to a scan interval, so a prompt stamped slightly
// after ended_at is still pre-crash. Five minutes is well past that and still
// shorter than any real reboot-and-resume.
const resumeGrace = 5 * 60 * 1000

// markResumed retires a crash verdict once the session has provably been used
// again: a human prompt in its transcript newer than the crash.
//
// A resume under the same sessionId usually shows up in the registry and the
// row simply goes live again. But a resume the scan never saw live — short,
// between ticks, no hooks installed — would leave the row 'crashed' and keep
// offering to restore work the user already restored. The transcript is the
// durable witness.
func markResumed(db *ledger.DB, sessionID string, lastMsgAt int64) {
	if lastMsgAt <= 0 {
		return
	}
	res, err := db.SQL().Exec(`
		UPDATE sessions SET state='ended', end_reason='resumed', status=NULL
		 WHERE session_id=? AND state='crashed' AND ? > COALESCE(ended_at,0) + ?`,
		sessionID, lastMsgAt, resumeGrace)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		_ = db.LogEvent(sessionID, "", "crash_resumed", "prompt after crash in transcript")
	}
}

// drainSpool applies hook payloads that could not be written at the time.
func drainSpool(db *ledger.DB, ignore []string) {
	path := filepath.Join(filepath.Dir(ledger.DefaultPath()), "spool.jsonl")
	f, err := os.Open(path)
	if err != nil {
		return
	}
	boot, _ := claudefsBootID(db)

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var ev map[string]any
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		id := gstr(ev, "session_id")
		if id == "" || ledger.IsEphemeral(gstr(ev, "cwd"), ignore) {
			continue
		}
		_ = db.Touch(ledger.Session{
			SessionID: id, Cwd: gstr(ev, "cwd"), State: "live",
			LastBootAlive: boot, Origin: "hook",
		})
	}
	f.Close()
	_ = os.Remove(path)
}

func claudefsBootID(db *ledger.DB) (string, error) {
	b, err := ledger.ReadBoot()
	return b.ID, err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// indexPrompts brings the prompt search index up to date. Search is a
// convenience, so a failure here is reported, never fatal to the scan.
func indexPrompts(db *ledger.DB, verbose bool) {
	n, err := db.IndexPrompts(claudefs.HistoryPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "index prompts:", err)
	}
	if verbose {
		fmt.Printf("prompts_indexed=%d\n", n)
	}
}
