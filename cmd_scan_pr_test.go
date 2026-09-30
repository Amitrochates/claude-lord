package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Amitrochates/claude-lord/internal/gh"
	"github.com/Amitrochates/claude-lord/internal/ledger"
)

func openTempLedger(t *testing.T) *ledger.DB {
	t.Helper()
	db, err := ledger.Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func seedPRs(t *testing.T, db *ledger.DB, n int) []string {
	t.Helper()
	var urls []string
	for i := 0; i < n; i++ {
		u := fmt.Sprintf("https://github.com/o/r/pull/%d", i)
		urls = append(urls, u)
		if err := db.Touch(ledger.Session{
			SessionID: fmt.Sprintf("s%02d", i), Cwd: "/r", State: "ended", Origin: "t",
			PRUrl: u, LastSeen: int64(1000 - i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	return urls
}

func TestRefreshPRBatch(t *testing.T) {
	unavailable := fmt.Errorf("%w: keyring", gh.ErrUnavailable)
	for _, tc := range []struct {
		name        string
		n           int
		view        func(string) (gh.Status, error)
		start       time.Time
		wantChecked int
		wantFailed  int
		wantCalls   int
		wantStop    bool
	}{
		{name: "capped per scan", n: 12,
			view:        func(string) (gh.Status, error) { return gh.Status{State: "OPEN"}, nil },
			wantChecked: prMaxPerScan, wantCalls: prMaxPerScan},
		{name: "unavailable stops the batch", n: 5,
			view:      func(string) (gh.Status, error) { return gh.Status{}, unavailable },
			wantCalls: 1, wantStop: true},
		{name: "per-url failure continues", n: 3,
			view: func(u string) (gh.Status, error) {
				if u == "https://github.com/o/r/pull/1" {
					return gh.Status{}, errors.New("Could not resolve")
				}
				return gh.Status{State: "MERGED"}, nil
			},
			wantChecked: 2, wantFailed: 1, wantCalls: 3},
		{name: "spent budget makes no calls", n: 3,
			view:  func(string) (gh.Status, error) { return gh.Status{State: "OPEN"}, nil },
			start: time.Now().Add(-prScanBudget - time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openTempLedger(t)
			seedPRs(t, db, tc.n)
			urls, err := db.DistinctOpenPRURLs(1 << 62)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			start := tc.start
			if start.IsZero() {
				start = time.Now()
			}
			res := refreshPRBatch(db, func(_ context.Context, u string) (gh.Status, error) {
				calls++
				return tc.view(u)
			}, urls, start)
			if res.checked != tc.wantChecked || res.failed != tc.wantFailed || calls != tc.wantCalls ||
				(res.unavailable != nil) != tc.wantStop {
				t.Errorf("checked=%d failed=%d calls=%d stop=%v; want %d/%d/%d/%v",
					res.checked, res.failed, calls, res.unavailable != nil,
					tc.wantChecked, tc.wantFailed, tc.wantCalls, tc.wantStop)
			}
		})
	}
}

// What the batch writes: states on success, a bare stamp on a per-URL
// failure, and nothing at all when gh is unavailable (so those URLs stay
// first in line).
func TestRefreshPRBatchWrites(t *testing.T) {
	db := openTempLedger(t)
	urls := seedPRs(t, db, 2)
	refreshPRBatch(db, func(_ context.Context, u string) (gh.Status, error) {
		if u == urls[1] {
			return gh.Status{}, errors.New("no access")
		}
		return gh.Status{State: "OPEN", Review: "APPROVED", Draft: true}, nil
	}, urls, time.Now())

	s0, _ := db.Get("s00")
	if s0.PRState != "OPEN" || s0.PRReview != "APPROVED" || !s0.PRDraft || s0.PRCheckedAt == 0 {
		t.Errorf("s00 = %+v", s0)
	}
	s1, _ := db.Get("s01")
	if s1.PRState != "" || s1.PRCheckedAt == 0 {
		t.Errorf("s01 = %+v", s1)
	}

	db2 := openTempLedger(t)
	urls = seedPRs(t, db2, 2)
	refreshPRBatch(db2, func(context.Context, string) (gh.Status, error) {
		return gh.Status{}, gh.ErrUnavailable
	}, urls, time.Now())
	if s, _ := db2.Get("s00"); s.PRCheckedAt != 0 {
		t.Errorf("unavailable stamped checked_at: %+v", s)
	}
}

func TestNoteGHErrorRateLimited(t *testing.T) {
	db := openTempLedger(t)
	for i := 0; i < 3; i++ {
		noteGHError(db, gh.ErrUnavailable, false)
	}
	var n int
	if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM events WHERE kind='gh_error'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("gh_error events = %d, want 1", n)
	}
}

// With enrichment disabled, refreshPRs must not even look for gh.
func TestRefreshPRsDisabled(t *testing.T) {
	db := openTempLedger(t)
	seedPRs(t, db, 1)
	t.Setenv("CLAUDE_LORD_GH", "0")
	t.Setenv("CLAUDE_LORD_GH_BIN", "/nonexistent/gh")
	refreshPRs(db, false)
	var n int
	_ = db.SQL().QueryRow(`SELECT COUNT(*) FROM events WHERE kind='gh_error'`).Scan(&n)
	if n != 0 {
		t.Errorf("disabled refresh logged %d gh_error", n)
	}
}
