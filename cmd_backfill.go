package main

import (
	"fmt"
	"os"
	"time"

	"github.com/Amitrochates/claude-lord/internal/claudefs"
	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/repo"
)

// parkedWindow: history older than this is treated as finished rather than
// merely parked. Purely a display default; nothing is deleted.
const parkedWindow = 14 * 24 * time.Hour

// cmdBackfill seeds the ledger from data that predates this tool.
//
// Two sources, in order of authority:
//  1. ~/.claude/history.jsonl — durable, survives reboots, and carries the
//     authoritative `project` path per session.
//  2. transcripts — richer (title, goal, PR, branch) but their directory slug
//     is lossy, so cwd is taken from inside the file, never from the path.
//
// Backfilled rows get last_boot_alive = NULL so they can never be mistaken for
// victims of a reboot. We have no boot history for them, and guessing would
// pollute the one query the product exists to answer.
func cmdBackfill(verbose bool) int {
	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "open ledger:", err)
		return 1
	}
	defer db.Close()

	boot, _, err := db.EnsureBoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "boot check:", err)
		return 1
	}

	hist, err := claudefs.ReadHistory()
	if err != nil {
		fmt.Fprintf(os.Stderr, "read history (continuing): %v\n", err)
	}

	// Live sessions win over any historical guess about state.
	liveIDs := map[string]bool{}
	if live, err := claudefs.LiveSessions(); err == nil {
		for _, ls := range live {
			liveIDs[ls.SessionID] = true
		}
	}

	// Resolving git costs three forks per call, so cache by directory — many
	// sessions share a cwd (every worktree of a repo resolves identically).
	repoCache := map[string]repo.Info{}
	resolve := func(dir string) repo.Info {
		if ri, ok := repoCache[dir]; ok {
			return ri
		}
		ri := repo.Resolve(dir)
		repoCache[dir] = ri
		return ri
	}

	ignore := ledger.IgnorePrefixes()
	cutoff := time.Now().Add(-parkedWindow).UnixMilli()
	seen := map[string]bool{}
	inserted := 0
	failed := 0

	// Pass 1: history.jsonl.
	for id, h := range hist {
		state := "ended"
		if h.LastMS >= cutoff {
			state = "parked"
		}
		// A row the ledger already settled keeps its verdict. Re-deriving state
		// from history recency turned crash victims back into 'parked' (with
		// end_reason still 'crash') on every re-run, hiding them from restore.
		if existing, err := db.Get(id); err == nil {
			state = existing.State
		}
		if liveIDs[id] {
			state = "live"
		}
		if ledger.IsEphemeral(h.Project, ignore) {
			state = "ended"
		}
		// A session running right now is owned by this boot, which is what lets
		// the scan demote it when it exits. Everything else stays boot-less.
		bootID := ""
		if state == "live" {
			bootID = boot.ID
		}
		ri := resolve(h.Project)
		if err := db.Touch(ledger.Session{
			SessionID:     id,
			Cwd:           h.Project,
			RepoRoot:      ri.RepoRoot,
			WorktreeRoot:  ri.WorktreeRoot,
			IsWorktree:    ri.IsWorktree,
			Branch:        ri.Branch,
			State:         state,
			Origin:        "history",
			FirstSeen:     h.LastMS,
			LastSeen:      h.LastMS,
			LastBootAlive: bootID,
			// last_boot_alive deliberately left empty for anything not live.
		}); err != nil {
			failed++
			if verbose {
				fmt.Fprintln(os.Stderr, "touch:", err)
			}
			continue
		}
		seen[id] = true
		inserted++
	}

	// Pass 2: transcripts — enriches pass 1 and catches sessions that never
	// appear in history.jsonl.
	paths, err := claudefs.ListTranscripts()
	if err != nil {
		fmt.Fprintln(os.Stderr, "list transcripts:", err)
	}
	enriched := 0
	for _, p := range paths {
		info, err := claudefs.ParseTail(p)
		if err != nil {
			continue
		}
		cwd := info.Cwd
		if h, ok := hist[info.SessionID]; ok && cwd == "" {
			cwd = h.Project
		}
		if cwd == "" {
			continue // no trustworthy cwd => cannot ever be resumed
		}

		s := ledger.Session{
			SessionID: info.SessionID,
			Cwd:       cwd,
			Title:     info.Title,
			Goal:      info.Goal,
			LastMsg:   info.LastMsg,
			LastMsgAt: info.LastMsgAt,
			PRUrl:     info.PRUrl,
			Branch:    info.Branch,
			Origin:    "transcript",
		}
		if !seen[info.SessionID] {
			ri := resolve(cwd)
			s.RepoRoot, s.WorktreeRoot = ri.RepoRoot, ri.WorktreeRoot
			s.IsWorktree = ri.IsWorktree
			if s.Branch == "" {
				s.Branch = ri.Branch
			}
			s.State = "ended"
			if liveIDs[info.SessionID] && !ledger.IsEphemeral(cwd, ignore) {
				s.State = "live"
			}
			st, err := os.Stat(p)
			if err == nil {
				s.FirstSeen = st.ModTime().UnixMilli()
				s.LastSeen = st.ModTime().UnixMilli()
			}
			inserted++
		} else {
			existing, err := db.Get(info.SessionID)
			if err != nil {
				continue
			}
			s.State = existing.State // do not regress state set in pass 1
		}
		if err := db.Touch(s); err == nil {
			_, _ = db.SQL().Exec(`UPDATE sessions SET transcript_path=? WHERE session_id=?`,
				p, info.SessionID)
			enriched++
		} else {
			failed++
			if verbose {
				fmt.Fprintln(os.Stderr, "enrich:", err)
			}
		}
	}

	if _, err := db.MarkEphemeral(ignore); err != nil {
		fmt.Fprintln(os.Stderr, "mark ephemeral:", err)
	}
	indexPrompts(db, verbose)

	fmt.Printf("backfill: %d sessions, %d enriched from transcripts\n", inserted, enriched)
	if failed > 0 {
		// Never let write failures pass as success — that is how the foreign-key
		// bug initially hid behind a plausible-looking count.
		fmt.Fprintf(os.Stderr, "warning: %d write(s) failed; re-run with -v for detail\n", failed)
	}
	fmt.Println("note: backfilled rows carry no boot history, so they are never")
	fmt.Println("      reported as reboot victims. Crash detection starts now.")
	return 0
}
