package ledger

import "testing"

// A restore after today's reboot must offer today's victims only — not every
// unclean boot still sitting in the ledger — and must pick "today" by session
// activity, because the boots' own timestamps come from an unreliable clock.
func TestCrashSetIsMostRecentBootOnly(t *testing.T) {
	db := openTemp(t)
	insertBoots(t, db)
	rows := []Session{
		{SessionID: "old1", LastBootAlive: "old-boot", LastSeen: 1000},
		{SessionID: "new1", LastBootAlive: "new-boot", LastSeen: 5000},
		{SessionID: "new2", LastBootAlive: "new-boot", LastSeen: 4000},
		{SessionID: "gone", LastBootAlive: "new-boot", LastSeen: 6000},
	}
	for _, s := range rows {
		s.Cwd, s.State, s.Origin, s.FirstSeen = "/x", "crashed", "registry", s.LastSeen
		if err := db.Touch(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetArchived([]string{"gone"}, true); err != nil {
		t.Fatal(err)
	}

	got, err := db.CrashSet()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range got {
		ids = append(ids, s.SessionID)
	}
	if len(ids) != 2 || ids[0] != "new1" || ids[1] != "new2" {
		t.Errorf("crash set = %v, want [new1 new2]", ids)
	}
}

// insertBoots records two dead boots whose power-on timestamps are inverted
// (the older claims to be newer, as a wrong RTC makes it), while their last
// heartbeats — written once the clock was right — are in true order.
func insertBoots(t *testing.T, db *DB) {
	t.Helper()
	for _, b := range []string{"old-boot", "new-boot"} {
		at := map[string]int64{"old-boot": 2_000_000_000, "new-boot": 1}[b]
		last := map[string]int64{"old-boot": 1000, "new-boot": 6000}[b]
		if _, err := db.sql.Exec(`INSERT INTO boots(boot_id, booted_at, first_seen, last_seen) VALUES(?,?,?,?)`,
			b, at, at*1000, last); err != nil {
			t.Fatal(err)
		}
	}
}

// Once the last crash's victims have all been dealt with — resumed (which
// moves a row to the current boot, or to ended/resumed) or put away — the
// last crash lost nothing more. An older crash's leftovers must not resurface
// as "lost to the last reboot".
func TestCrashSetDoesNotFallBackToOlderCrash(t *testing.T) {
	db := openTemp(t)
	insertBoots(t, db)
	for _, s := range []Session{
		{SessionID: "old1", LastBootAlive: "old-boot", LastSeen: 900, State: "crashed"},
		{SessionID: "new1", LastBootAlive: "new-boot", LastSeen: 5000, State: "ended"}, // resumed
		{SessionID: "new2", LastBootAlive: "new-boot", LastSeen: 4000, State: "crashed"},
	} {
		s.Cwd, s.Origin, s.FirstSeen = "/x", "registry", s.LastSeen
		if err := db.Touch(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetDone([]string{"new2"}, true); err != nil {
		t.Fatal(err)
	}
	got, err := db.CrashSet()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("crash set = %v, want none: the last crash's victims are all handled", got[0].SessionID)
	}
}
