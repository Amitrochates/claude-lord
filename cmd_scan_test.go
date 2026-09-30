package main

import (
	"path/filepath"
	"testing"

	"github.com/Amitrochates/claude-lord/internal/claudefs"
	"github.com/Amitrochates/claude-lord/internal/ledger"
)

func scanTestDB(t *testing.T) *ledger.DB {
	t.Helper()
	db, err := ledger.Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, b := range []string{"cur", "old"} {
		if _, err := db.SQL().Exec(`INSERT INTO boots(boot_id, booted_at, first_seen, last_seen)
			VALUES(?,1,1,1)`, b); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestMarkVanished(t *testing.T) {
	db := scanTestDB(t)
	rows := []ledger.Session{
		{SessionID: "running", State: "live", LastBootAlive: "cur"},
		{SessionID: "gone", State: "live", LastBootAlive: "cur"},
		{SessionID: "parked-gone", State: "parked", LastBootAlive: "cur"},
		// Backfill wrote it live with no boot: previously unreachable.
		{SessionID: "bootless-live", State: "live"},
		// Boot-less parked rows are history, not liveness claims.
		{SessionID: "bootless-parked", State: "parked"},
		// Another boot's leftovers belong to SettleStaleBoots.
		{SessionID: "old-boot", State: "live", LastBootAlive: "old"},
	}
	for _, s := range rows {
		s.Cwd, s.Origin = "/w", "test"
		if err := db.Touch(s); err != nil {
			t.Fatal(err)
		}
	}

	n, err := markVanished(db, "cur", map[string]bool{"running": true})
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("vanished = %d, want 3", n)
	}
	want := map[string]string{
		"running": "live/", "gone": "ended/vanished", "parked-gone": "ended/vanished",
		"bootless-live": "ended/vanished", "bootless-parked": "parked/", "old-boot": "live/",
	}
	for id, w := range want {
		got, _ := db.Get(id)
		if s := got.State + "/" + got.EndReason; s != w {
			t.Errorf("%s = %s, want %s", id, s, w)
		}
	}
}

func TestMarkResumed(t *testing.T) {
	const crashAt = 1_000_000
	cases := []struct {
		name      string
		state     string
		lastMsgAt int64
		want      string
	}{
		{"prompt after crash", "crashed", crashAt + resumeGrace + 1, "ended/resumed"},
		{"prompt just before death, after last heartbeat", "crashed", crashAt + 30_000, "crashed/crash"},
		{"prompt long before", "crashed", crashAt - 1, "crashed/crash"},
		{"no prompt", "crashed", 0, "crashed/crash"},
		{"not crashed", "ended", crashAt * 10, "ended/crash"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := scanTestDB(t)
			_ = db.Touch(ledger.Session{SessionID: "s", Cwd: "/w", State: c.state, Origin: "test"})
			_, _ = db.SQL().Exec(`UPDATE sessions SET end_reason='crash', ended_at=?`, crashAt)
			markResumed(db, "s", c.lastMsgAt)
			got, _ := db.Get("s")
			if s := got.State + "/" + got.EndReason; s != c.want {
				t.Errorf("= %s, want %s", s, c.want)
			}
		})
	}
}

func TestEnrichSessionNewPRDropsOldState(t *testing.T) {
	db := scanTestDB(t)
	const old, next = "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2"
	if err := db.Touch(ledger.Session{SessionID: "s", Cwd: "/r", State: "ended", Origin: "t", PRUrl: old}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPRByURL(old, "MERGED", "APPROVED", false, 10); err != nil {
		t.Fatal(err)
	}
	enrich := func(url string) ledger.Session {
		t.Helper()
		if err := enrichSession(db, "/t.jsonl", claudefs.TranscriptInfo{
			SessionID: "s", Title: "T", Branch: "b", PRUrl: url}); err != nil {
			t.Fatal(err)
		}
		s, err := db.Get("s")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := enrich(old); s.PRState != "MERGED" || s.Title != "T" || s.Branch != "b" {
		t.Fatalf("same URL: %+v", s)
	}
	if s := enrich(""); s.PRUrl != old || s.PRState != "MERGED" {
		t.Fatalf("no URL: %+v", s)
	}
	if s := enrich(next); s.PRUrl != next || s.PRState != "" || s.PRReview != "" || s.PRCheckedAt != 0 {
		t.Errorf("new PR kept old state: %+v", s)
	}
}
