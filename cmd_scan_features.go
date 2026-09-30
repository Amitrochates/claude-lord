package main

import (
	"fmt"
	"os"

	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/workspace"
)

// mapFeatures links sessions to the workspace feature whose member directory
// holds their cwd. A no-op unless CLAUDE_LORD_WORKSPACES is set.
//
// Only matches are written. A workspace tool removes the workspace when the
// feature lands, and the sessions that built it are exactly the ones worth
// still finding by feature afterwards — so a session that matches nothing
// keeps whatever it was last linked to rather than being blanked.
func mapFeatures(db *ledger.DB, verbose bool) {
	if len(workspace.Dirs()) == 0 {
		return
	}
	m, errs := workspace.FromEnv()
	if verbose {
		for _, err := range errs {
			fmt.Fprintln(os.Stderr, "workspaces:", err)
		}
	}
	all, err := db.ListWith(ledger.ListOpts{IncludeArchived: true})
	if err != nil {
		fmt.Fprintln(os.Stderr, "map features:", err)
		return
	}
	updates := featureUpdates(m, all)
	if len(updates) > 0 {
		if err := db.SetFeatures(updates); err != nil {
			fmt.Fprintln(os.Stderr, "map features:", err)
			return
		}
	}
	if verbose {
		fmt.Printf("workspaces=%d features_changed=%d\n", len(m.Workspaces), len(updates))
	}
}

// featureUpdates returns the links that differ from what the ledger holds,
// so an unchanged scan writes nothing.
func featureUpdates(m *workspace.Map, sessions []ledger.Session) map[string][2]string {
	out := map[string][2]string{}
	for _, s := range sessions {
		link, ok := m.Lookup(workspace.Resolve(s.Cwd))
		if !ok {
			continue
		}
		if link.Feature != s.Feature || link.Task != s.Task {
			out[s.SessionID] = [2]string{link.Feature, link.Task}
		}
	}
	return out
}
