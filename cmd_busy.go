package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Amitrochates/claude-lord/internal/claudefs"
	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/workspace"
)

// cmdBusy answers "is any Claude Code session running in here?" for a tool
// about to delete a directory (a workspace tool removing a worktree). Deleting
// the cwd out from under a live session strands it mid-task.
//
//	busy <path> [--json]   exit 0: none, 1: some (listed), 2: error
//
// Liveness comes straight from Claude Code's registry, each entry checked
// against /proc — never from the ledger's live column, which lags the truth
// by up to a scan interval in both directions: a session started seconds ago
// is not in it yet, and one killed seconds ago still is.
//
// If <path> directly contains symlinks, their targets are checked too, so
// pointing this at a workspace directory of member symlinks covers the
// worktrees it links rather than just the directory of links.
func cmdBusy(args []string) int {
	var path string
	asJSON := false
	for _, a := range args {
		switch {
		case a == "--json":
			asJSON = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintln(os.Stderr, "unknown flag:", a)
			return 2
		case path != "":
			fmt.Fprintln(os.Stderr, "busy takes one path")
			return 2
		default:
			path = a
		}
	}
	if path == "" {
		fmt.Fprintln(os.Stderr, "usage: claude-lord busy <path> [--json]")
		return 2
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "busy:", err)
		return 2
	}

	live, err := claudefs.LiveSessions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "read registry:", err)
		return 2
	}
	hits := busySessions(live, busyTargets(abs))
	titles := busyTitles(hits)

	if asJSON {
		type row struct {
			SessionID string `json:"session_id"`
			PID       int    `json:"pid"`
			Cwd       string `json:"cwd"`
			Status    string `json:"status,omitempty"`
			Name      string `json:"name,omitempty"`
			Title     string `json:"title,omitempty"`
			StartedAt int64  `json:"started_at,omitempty"`
		}
		out := struct {
			Path     string `json:"path"`
			Sessions []row  `json:"sessions"`
		}{Path: abs, Sessions: []row{}}
		for _, h := range hits {
			out.Sessions = append(out.Sessions, row{h.SessionID, h.PID, h.Cwd, h.Status, h.Name,
				titles[h.SessionID], h.StartedAt})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return 2
		}
	} else if len(hits) > 0 {
		fmt.Printf("%d live Claude Code session(s) under %s:\n", len(hits), abs)
		for _, h := range hits {
			t := titles[h.SessionID]
			if t == "" {
				t = h.Name
			}
			fmt.Printf("  %s  pid %-7d %-5s %s  %s\n", h.SessionID[:min(8, len(h.SessionID))],
				h.PID, h.Status, tildeHome(h.Cwd), t)
		}
	}
	if len(hits) > 0 {
		return 1
	}
	return 0
}

// busyTargets is the resolved path plus the resolved targets of symlinks
// directly inside it.
func busyTargets(abs string) []string {
	targets := []string{workspace.Resolve(abs)}
	ents, err := os.ReadDir(abs)
	if err != nil {
		return targets
	}
	for _, e := range ents {
		if e.Type()&os.ModeSymlink == 0 {
			continue
		}
		if p, err := filepath.EvalSymlinks(filepath.Join(abs, e.Name())); err == nil {
			targets = append(targets, p)
		}
	}
	return targets
}

// busySessions keeps the live sessions whose resolved cwd is at or below any
// target.
func busySessions(live []claudefs.LiveSession, targets []string) []claudefs.LiveSession {
	var out []claudefs.LiveSession
	for _, ls := range live {
		cwd := workspace.Resolve(ls.Cwd)
		for _, t := range targets {
			if workspace.Within(cwd, t) {
				out = append(out, ls)
				break
			}
		}
	}
	return out
}

// busyTitles decorates hits with ledger titles. Best-effort: the answer is
// already complete without them, so a missing or locked ledger is not an
// error — and with no hits the ledger is not opened at all.
func busyTitles(hits []claudefs.LiveSession) map[string]string {
	out := map[string]string{}
	if len(hits) == 0 {
		return out
	}
	if _, err := os.Stat(ledger.DefaultPath()); err != nil {
		return out // never create a ledger just to decorate output
	}
	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		return out
	}
	defer db.Close()
	for _, h := range hits {
		if s, err := db.Get(h.SessionID); err == nil {
			out[h.SessionID] = s.DisplayTitle()
		}
	}
	return out
}
