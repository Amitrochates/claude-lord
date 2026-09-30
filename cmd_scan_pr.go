package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Amitrochates/claude-lord/internal/gh"
	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// PR enrichment budget. The scan runs every 60s under a 60s systemd timeout
// and must stay cheap, so each run asks about a few PRs and rotates through
// the rest on later runs (DistinctOpenPRURLs orders stalest first). A PR is
// re-asked at most every prRecheckAfter; merged and closed PRs never again.
const (
	prMaxPerScan    = 8
	prRecheckAfter  = 10 * time.Minute
	prPerCallLimit  = 10 * time.Second
	prScanBudget    = 20 * time.Second
	ghErrorInterval = time.Hour
)

// refreshPRs asks GitHub about stale open PRs. Never fails the scan: with gh
// missing, logged out, or its keyring unreachable from the systemd user
// service, the badges just stay as they were.
func refreshPRs(db *ledger.DB, verbose bool) {
	client, on := gh.FromEnv()
	if !on {
		return
	}
	now := time.Now()
	urls, err := db.DistinctOpenPRURLs(now.Add(-prRecheckAfter).UnixMilli())
	if err != nil {
		fmt.Fprintln(os.Stderr, "pr refresh:", err)
		return
	}
	res := refreshPRBatch(db, client.View, urls, now)
	if res.unavailable != nil {
		noteGHError(db, res.unavailable, verbose)
	}
	if verbose {
		fmt.Printf("prs_checked=%d prs_failed=%d prs_pending=%d\n",
			res.checked, res.failed, len(urls)-res.checked-res.failed)
	}
}

type prBatchResult struct {
	checked, failed int
	unavailable     error // set when the batch stopped because gh cannot work at all
}

// refreshPRBatch is refreshPRs minus the environment: view is injected so
// the budget and failure handling can be tested without a real gh.
func refreshPRBatch(db *ledger.DB, view func(context.Context, string) (gh.Status, error),
	urls []string, now time.Time) prBatchResult {
	var res prBatchResult
	deadline := now.Add(prScanBudget)
	for i, url := range urls {
		if i >= prMaxPerScan {
			break
		}
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		// Not min(): the main package's own int min shadows the builtin.
		if left > prPerCallLimit {
			left = prPerCallLimit
		}
		ctx, cancel := context.WithTimeout(context.Background(), left)
		st, err := view(ctx, url)
		cancel()
		at := time.Now().UnixMilli()
		switch {
		case errors.Is(err, gh.ErrUnavailable):
			// Every remaining call would hit the same wall; stop, and leave
			// checked_at alone so these URLs are first in line once it works.
			res.unavailable = err
			return res
		case err != nil:
			// This URL alone is bad (no access, deleted, not a GitHub PR).
			// Stamp it so it rotates to the back instead of eating the budget
			// of every future run.
			_ = db.MarkPRChecked(url, at)
			res.failed++
		default:
			if err := db.SetPRByURL(url, st.State, st.Review, st.Draft, at); err != nil {
				fmt.Fprintln(os.Stderr, "pr refresh:", err)
				continue
			}
			res.checked++
		}
	}
	return res
}

// noteGHError reports a gh outage without flooding anything: to stderr only
// when verbose (the timer's journal would otherwise get a line a minute for as
// long as the keyring is locked), and to the audit trail at most hourly, so
// `claude-lord doctor` and a reader of events can still see it happened.
func noteGHError(db *ledger.DB, err error, verbose bool) {
	if verbose {
		fmt.Fprintln(os.Stderr, "pr refresh skipped:", err)
	}
	var last int64
	_ = db.SQL().QueryRow(`SELECT COALESCE(MAX(ts),0) FROM events WHERE kind='gh_error'`).Scan(&last)
	if ledger.NowMS()-last < ghErrorInterval.Milliseconds() {
		return
	}
	_ = db.LogEvent("", "", "gh_error", err.Error())
}
