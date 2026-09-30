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
	if crashed > 0 {
		fmt.Printf("detected reboot: %d session(s) marked crashed\n", crashed)
	}

	drainSpool(db)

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

func markVanished(db *ledger.DB, bootID string, liveIDs map[string]bool) (int, error) {
	rows, err := db.SQL().Query(
		`SELECT session_id FROM sessions WHERE state IN ('live','parked') AND last_boot_alive=?`,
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

		// Only enrich sessions we already track; do not invent rows here
		// (backfill owns that, and it sets last_boot_alive correctly).
		_, _ = db.SQL().Exec(`
			UPDATE sessions SET
				title       = COALESCE(NULLIF(?,''), title),
				goal        = COALESCE(NULLIF(?,''), goal),
				goal_at     = CASE WHEN ?>0 THEN ? ELSE goal_at END,
				last_msg    = COALESCE(NULLIF(?,''), last_msg),
				last_msg_at = CASE WHEN ?>0 THEN ? ELSE last_msg_at END,
				pr_url      = COALESCE(NULLIF(?,''), pr_url),
				git_branch  = COALESCE(NULLIF(?,''), git_branch),
				transcript_path = ?
			WHERE session_id = ?`,
			info.Title, info.Goal, info.GoalAt, info.GoalAt,
			info.LastMsg, info.LastMsgAt, info.LastMsgAt, info.PRUrl,
			info.Branch, p, info.SessionID)
		updated++
	}
	return updated
}

// drainSpool applies hook payloads that could not be written at the time.
func drainSpool(db *ledger.DB) {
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
		if id == "" {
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
