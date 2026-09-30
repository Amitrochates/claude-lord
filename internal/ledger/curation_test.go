package ledger

import (
	"errors"
	"fmt"
	"testing"
)

func mustGet(t *testing.T, db *DB, id string) Session {
	t.Helper()
	s, err := db.Get(id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	return s
}

func eventCount(t *testing.T, db *DB, id, kind string) int {
	t.Helper()
	var n int
	if err := db.sql.QueryRow(
		`SELECT COUNT(*) FROM events WHERE session_id=? AND kind=?`, id, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCurationRoundTrip(t *testing.T) {
	db := openTemp(t)
	if err := db.Touch(Session{SessionID: "abc", Cwd: "/r", State: "ended", Origin: "t", Title: "ai title"}); err != nil {
		t.Fatal(err)
	}

	if err := db.SetUserTitle("abc", "  mine  "); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, db, "abc"); got.UserTitle != "mine" || got.DisplayTitle() != "mine" {
		t.Errorf("after rename: %q / %q", got.UserTitle, got.DisplayTitle())
	}
	if err := db.SetUserTitle("abc", ""); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, db, "abc"); got.UserTitle != "" || got.DisplayTitle() != "ai title" {
		t.Errorf("after clear: %q / %q", got.UserTitle, got.DisplayTitle())
	}

	if err := db.SetNote("abc", "remember X"); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, db, "abc"); got.Notes != "remember X" {
		t.Errorf("note = %q", got.Notes)
	}

	if err := db.SetDone([]string{"abc"}, true); err != nil {
		t.Fatal(err)
	}
	first := mustGet(t, db, "abc").DoneAt
	if first == 0 {
		t.Fatal("DoneAt not set")
	}
	// Re-marking must not move the original timestamp.
	if _, err := db.sql.Exec(`UPDATE user_data SET done_at=5 WHERE session_id='abc'`); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDone([]string{"abc"}, true); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, db, "abc").DoneAt; got != 5 {
		t.Errorf("re-done moved DoneAt to %d", got)
	}
	if err := db.SetDone([]string{"abc"}, false); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, db, "abc").DoneAt; got != 0 {
		t.Errorf("undone DoneAt = %d", got)
	}

	if err := db.SetArchived([]string{"abc"}, true); err != nil {
		t.Fatal(err)
	}
	if !mustGet(t, db, "abc").Archived {
		t.Error("not archived")
	}
	if err := db.SetArchived([]string{"abc"}, false); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, db, "abc")
	if got.Archived {
		t.Error("still archived")
	}
	// Curation never disturbs the derived columns.
	if got.Title != "ai title" || got.Notes != "remember X" {
		t.Errorf("collateral damage: %+v", got)
	}

	for kind, want := range map[string]int{
		"rename": 2, "note": 1, "done": 2, "undone": 1, "archive": 1, "unarchive": 1,
	} {
		if n := eventCount(t, db, "abc", kind); n != want {
			t.Errorf("events[%s] = %d, want %d", kind, n, want)
		}
	}
}

// A bulk action naming an unknown id must change nothing at all.
func TestBulkCurationIsAtomic(t *testing.T) {
	db := openTemp(t)
	seed(t, db, 2, "ended")
	err := db.SetArchived([]string{"s000", "nope", "s001"}, true)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	for _, id := range []string{"s000", "s001"} {
		if mustGet(t, db, id).Archived {
			t.Errorf("%s archived despite failed batch", id)
		}
	}
	if err := db.SetUserTitle("nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("rename unknown: %v", err)
	}
}

func TestResolveID(t *testing.T) {
	db := openTemp(t)
	for _, id := range []string{"aaaa1111", "aaaa2222", "bbbb", "bbbb5"} {
		if err := db.Touch(Session{SessionID: id, Cwd: "/r", State: "ended", Origin: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		in, want string
		err      error
	}{
		{"aaaa1", "aaaa1111", nil},
		{"aaaa2222", "aaaa2222", nil},
		{"aaaa", "", ErrAmbiguous},
		{"bbbb", "bbbb", nil}, // exact match beats being a prefix of bbbb5
		{"bbbb5", "bbbb5", nil},
		{"zz", "", ErrNotFound},
		{"", "", ErrNotFound},
		{"%", "", ErrNotFound},
		{"a_a", "", ErrNotFound},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := db.ResolveID(tc.in)
			if tc.err != nil {
				if !errors.Is(err, tc.err) {
					t.Fatalf("err = %v, want %v", err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestSetPRAppliesToEverySessionOnTheURL(t *testing.T) {
	db := openTemp(t)
	const url = "https://github.com/o/r/pull/1"
	for i, u := range []string{url, url, "https://github.com/o/r/pull/2", ""} {
		if err := db.Touch(Session{
			SessionID: fmt.Sprintf("p%d", i), Cwd: "/r", State: "ended", Origin: "t",
			PRUrl: u, LastSeen: int64(100 + i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	urls, err := db.DistinctOpenPRURLs(1000)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(urls) != "[https://github.com/o/r/pull/2 "+url+"]" {
		t.Errorf("unchecked urls = %v", urls)
	}

	if err := db.SetPR("p0", "OPEN", "APPROVED", true, 500); err != nil {
		t.Fatal(err)
	}
	p1 := mustGet(t, db, "p1")
	if p1.PRState != "OPEN" || p1.PRReview != "APPROVED" || !p1.PRDraft || p1.PRCheckedAt != 500 {
		t.Errorf("sibling not updated: %+v", p1)
	}
	if p2 := mustGet(t, db, "p2"); p2.PRState != "" || p2.PRCheckedAt != 0 {
		t.Errorf("other PR touched: %+v", p2)
	}

	// Checked at 500: stale relative to 1000, fresh relative to 400.
	for _, tc := range []struct {
		before int64
		want   string
	}{
		{1000, "[https://github.com/o/r/pull/2 " + url + "]"},
		{400, "[https://github.com/o/r/pull/2]"},
	} {
		urls, err := db.DistinctOpenPRURLs(tc.before)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(urls) != tc.want {
			t.Errorf("staleBefore=%d: %v, want %s", tc.before, urls, tc.want)
		}
	}

	// Terminal states are never re-checked.
	if err := db.SetPRByURL(url, "MERGED", "", false, 10); err != nil {
		t.Fatal(err)
	}
	urls, _ = db.DistinctOpenPRURLs(1 << 62)
	if fmt.Sprint(urls) != "[https://github.com/o/r/pull/2]" {
		t.Errorf("after merge: %v", urls)
	}

	// A session without a PR is updated alone rather than matching every
	// other PR-less row on pr_url = ''.
	if err := db.SetPR("p3", "OPEN", "", false, 1); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, db, "p3"); got.PRState != "OPEN" {
		t.Errorf("p3 = %+v", got)
	}
}

func TestSetFeatures(t *testing.T) {
	db := openTemp(t)
	seed(t, db, 3, "ended")
	if err := db.SetFeature("s000", "feat-a", "T-1"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetFeatures(map[string][2]string{
		"s001": {"feat-b", ""},
		"s002": {"feat-c", "T-3"},
		"s000": {"", ""}, // clears
	}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][2]string{
		"s000": {"", ""}, "s001": {"feat-b", ""}, "s002": {"feat-c", "T-3"},
	} {
		got := mustGet(t, db, id)
		if got.Feature != want[0] || got.Task != want[1] {
			t.Errorf("%s = %q/%q, want %v", id, got.Feature, got.Task, want)
		}
	}
}

// Archived rows leave the default listing but stay reachable; done rows stay
// in it, because finished work is still a record worth seeing.
func TestListWithCuratedStates(t *testing.T) {
	db := openTemp(t)
	seed(t, db, 4, "ended")
	if err := db.SetArchived([]string{"s000"}, true); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDone([]string{"s001"}, true); err != nil {
		t.Fatal(err)
	}

	ids := func(o ListOpts) []string {
		t.Helper()
		list, err := db.ListWith(o)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, s := range list {
			out = append(out, s.SessionID)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		o    ListOpts
		want string
	}{
		{"default hides archived", ListOpts{}, "[s003 s002 s001]"},
		{"include archived", ListOpts{IncludeArchived: true}, "[s003 s002 s001 s000]"},
		{"state archived", ListOpts{State: "archived"}, "[s000]"},
		{"state done", ListOpts{State: "done"}, "[s001]"},
		{"raw state", ListOpts{State: "ended"}, "[s003 s002 s001]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fmt.Sprint(ids(tc.o)); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

// A capped refresher must rotate: never-checked first, then the longest
// unchecked, with recency only breaking ties. And a URL GitHub will not answer
// for, once stamped, must stop heading the queue without losing its state.
func TestDistinctOpenPRURLsRotatesAndMarkPRChecked(t *testing.T) {
	db := openTemp(t)
	for i, u := range []string{"u/a", "u/b", "u/c"} {
		if err := db.Touch(Session{
			SessionID: fmt.Sprintf("r%d", i), Cwd: "/r", State: "ended", Origin: "t",
			PRUrl: u, LastSeen: int64(100 + i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Recently active, but checked most recently of all: goes last.
	if err := db.SetPRByURL("u/c", "OPEN", "APPROVED", false, 50); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPRByURL("u/a", "OPEN", "", false, 20); err != nil {
		t.Fatal(err)
	}
	urls, err := db.DistinctOpenPRURLs(1000)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(urls); got != "[u/b u/a u/c]" {
		t.Errorf("order = %s, want [u/b u/a u/c]", got)
	}

	if err := db.MarkPRChecked("u/c", 900); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, db, "r2"); got.PRState != "OPEN" || got.PRReview != "APPROVED" || got.PRCheckedAt != 900 {
		t.Errorf("mark changed state: %+v", got)
	}
	urls, _ = db.DistinctOpenPRURLs(800)
	if got := fmt.Sprint(urls); got != "[u/b u/a]" {
		t.Errorf("after mark = %s", got)
	}
}

// A session that moves on to a new PR must not inherit the old one's GitHub
// state: a MERGED badge would sit on the new, open PR, and since merged URLs
// are never re-asked, it would stay wrong for good.
func TestNewPRURLDropsOldPRState(t *testing.T) {
	db := openTemp(t)
	const old, next = "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2"
	touch := func(url string) {
		t.Helper()
		if err := db.Touch(Session{SessionID: "s", Cwd: "/r", State: "ended", Origin: "t", PRUrl: url}); err != nil {
			t.Fatal(err)
		}
	}
	touch(old)
	if err := db.SetPRByURL(old, "MERGED", "APPROVED", true, 10); err != nil {
		t.Fatal(err)
	}
	touch("")  // a caller that knows no PR changes nothing
	touch(old) // nor does re-reporting the same one
	if got := mustGet(t, db, "s"); got.PRState != "MERGED" || got.PRCheckedAt != 10 {
		t.Fatalf("same URL lost its state: %+v", got)
	}
	touch(next)
	got := mustGet(t, db, "s")
	if got.PRUrl != next || got.PRState != "" || got.PRReview != "" || got.PRDraft || got.PRCheckedAt != 0 {
		t.Errorf("new PR kept the old PR's state: %+v", got)
	}
	urls, err := db.DistinctOpenPRURLs(1 << 62)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(urls) != "["+next+"]" {
		t.Errorf("new PR not queued for a check: %v", urls)
	}
}
