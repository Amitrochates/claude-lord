package ledger

import "testing"

// A restore after today's reboot must offer today's victims only — not every
// unclean boot still sitting in the ledger — and must pick "today" by session
// activity, because the boots' own timestamps come from an unreliable clock.
func TestCrashSetIsMostRecentBootOnly(t *testing.T) {
	db := openTemp(t)
	for _, b := range []string{"old-boot", "new-boot"} {
		// booted_at deliberately inverted: the older boot claims to be newer.
		at := map[string]int64{"old-boot": 2_000_000_000, "new-boot": 1}[b]
		if _, err := db.sql.Exec(`INSERT INTO boots(boot_id, booted_at, first_seen, last_seen) VALUES(?,?,?,?)`,
			b, at, at, at); err != nil {
			t.Fatal(err)
		}
	}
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
