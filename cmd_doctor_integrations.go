package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Amitrochates/claude-lord/internal/gh"
	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/workspace"
)

// doctorIntegrations reports on the optional seams. gh problems are warnings,
// never failures: PR badges are decoration, and a machine without GitHub is a
// supported configuration. A configured workspace root that does not exist is
// a failure, because it is a typo silently mapping nothing.
func doctorIntegrations(db *ledger.DB, check func(string, bool, string)) {
	warn := func(name, detail string) { fmt.Printf("  [warn] %-38s %s\n", name, detail) }
	fmt.Println("\nintegrations:")

	if client, on := gh.FromEnv(); !on {
		fmt.Printf("  [off ] %-38s %s\n", "gh pr enrichment", "CLAUDE_LORD_GH=0")
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := client.AuthStatus(ctx)
		cancel()
		switch {
		case err == nil:
			check("gh available and logged in", true, client.Bin)
		case errors.Is(err, gh.ErrUnavailable):
			warn("gh available and logged in", fmt.Sprintf("%v — PR badges will not refresh", err))
		default:
			warn("gh available and logged in", err.Error())
		}
		var last int64
		var detail string
		_ = db.SQL().QueryRow(`SELECT COALESCE(MAX(ts),0), COALESCE(
			(SELECT detail FROM events WHERE kind='gh_error' ORDER BY ts DESC LIMIT 1),'')
			FROM events WHERE kind='gh_error'`).Scan(&last, &detail)
		if last > 0 && time.Since(time.UnixMilli(last)) < 24*time.Hour {
			// The scan runs under systemd, whose environment differs from
			// this shell's: gh can work here and fail there.
			warn("scan-time gh errors (24h)", fmt.Sprintf("%s ago: %s", age(last), detail))
		}
		var withState, withURL int
		_ = db.SQL().QueryRow(`SELECT COUNT(DISTINCT pr_url) FROM sessions WHERE COALESCE(pr_url,'')!=''`).Scan(&withURL)
		_ = db.SQL().QueryRow(`SELECT COUNT(DISTINCT pr_url) FROM sessions
			WHERE COALESCE(pr_url,'')!='' AND COALESCE(pr_state,'')!=''`).Scan(&withState)
		check("prs with known state", true, fmt.Sprintf("%d/%d distinct PR(s)", withState, withURL))
	}

	dirs := workspace.Dirs()
	if len(dirs) == 0 {
		fmt.Printf("  [off ] %-38s %s\n", "workspace feature mapping", "CLAUDE_LORD_WORKSPACES unset")
		return
	}
	for _, d := range dirs {
		st, err := os.Stat(d)
		check("workspace root exists", err == nil && st.IsDir(), d)
	}
	m, _ := workspace.FromEnv()
	var mapped int
	_ = db.SQL().QueryRow(`SELECT COUNT(*) FROM sessions WHERE COALESCE(feature,'')!=''`).Scan(&mapped)
	check("workspaces found", true, fmt.Sprintf("%d workspace(s), marker %s", len(m.Workspaces), workspace.Marker()))
	check("sessions mapped to a feature", true, fmt.Sprintf("%d session(s)", mapped))
}
