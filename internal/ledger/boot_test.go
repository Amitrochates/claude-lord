package ledger

import (
	"strings"
	"testing"
)

func TestParseBtime(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    int64
		wantErr bool
	}{
		{"typical", "cpu  1 2 3\nintr 5\nbtime 1790690501\nprocesses 9\n", 1790690501, false},
		{"extra spaces", "btime   1790690501  \n", 1790690501, false},
		{"lookalike key", "btimex 5\nbtime 7\n", 7, false},
		{"missing", "cpu 1\n", 0, true},
		{"garbage", "btime soon\n", 0, true},
		{"zero", "btime 0\n", 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseBtime(strings.NewReader(c.in))
			if (err != nil) != c.wantErr || got != c.want {
				t.Errorf("parseBtime = %d, %v; want %d, err=%v", got, err, c.want, c.wantErr)
			}
		})
	}
}

func bootRow(t *testing.T, db *DB, id string) (bootedAt int64, clean int) {
	t.Helper()
	if err := db.sql.QueryRow(`SELECT booted_at, ended_cleanly FROM boots WHERE boot_id=?`, id).
		Scan(&bootedAt, &clean); err != nil {
		t.Fatal(err)
	}
	return
}

// The regression: boots first seen under a months-early RTC clock sorted as
// ancient by first_seen, so the settle pass picked the wrong "previous" boot
// and their sessions stayed live forever. Every non-current boot must settle,
// whatever its timestamps say.
func TestSettleIgnoresClockSkew(t *testing.T) {
	db := openTemp(t)
	const day = 86_400_000
	aug := int64(1_786_000_000_000)
	apr := int64(1_776_278_000_000) // what the broken RTC reported

	steps := []struct {
		boot  string
		at    int64
		clean bool
	}{
		{"b-good", aug, false},
		{"b-skew1", apr, true}, // first seen under the bad clock; shut down cleanly
		{"b-skew2", apr + 17_000, false},
	}
	for i, st := range steps {
		if _, err := db.ensureBoot(BootInfo{ID: st.boot, BootedAt: st.at / 1000}, st.at); err != nil {
			t.Fatal(err)
		}
		// Clock catches up later in the boot; heartbeat at real time.
		if _, err := db.ensureBoot(BootInfo{ID: st.boot, BootedAt: st.at / 1000}, aug+int64(i+1)*day); err != nil {
			t.Fatal(err)
		}
		_ = db.Touch(Session{SessionID: "s-" + st.boot, Cwd: "/w", State: "live",
			LastBootAlive: st.boot, Origin: "registry"})
		if st.clean {
			_, _ = db.sql.Exec(`UPDATE boots SET ended_cleanly=1 WHERE boot_id=?`, st.boot)
		}
	}

	n, err := db.ensureBoot(BootInfo{ID: "b-now", BootedAt: (aug + 5*day) / 1000}, aug+5*day)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("crashed = %d, want 1 (only b-skew2 was both unclean and still live)", n)
	}
	want := map[string]string{
		"s-b-good":  "crashed/crash", // settled when b-skew1 appeared
		"s-b-skew1": "ended/shutdown",
		"s-b-skew2": "crashed/crash",
	}
	for id, w := range want {
		got, _ := db.Get(id)
		if s := got.State + "/" + got.EndReason; s != w {
			t.Errorf("%s = %s, want %s", id, s, w)
		}
	}
	if n, _ := db.SettleStaleBoots("b-now"); n != 0 {
		t.Errorf("re-settle marked %d, want 0 (idempotent)", n)
	}
}

// Rows left behind by an unsettled boot (the pre-fix data) are caught by the
// scan-time pass, and a row of the current boot is never touched.
func TestSettleStaleBootsRepairsLeftovers(t *testing.T) {
	db := openTemp(t)
	_, _ = db.ensureBoot(BootInfo{ID: "old", BootedAt: 100}, 100_000)
	_, _ = db.ensureBoot(BootInfo{ID: "cur", BootedAt: 200}, 200_000)
	_ = db.Touch(Session{SessionID: "leftover", Cwd: "/w", State: "live", LastBootAlive: "old", Origin: "registry"})
	_ = db.Touch(Session{SessionID: "current", Cwd: "/w", State: "live", LastBootAlive: "cur", Origin: "registry"})
	_ = db.Touch(Session{SessionID: "history", Cwd: "/w", State: "parked", Origin: "history"})

	n, err := db.SettleStaleBoots("cur")
	if err != nil || n != 1 {
		t.Fatalf("settled %d (%v), want 1", n, err)
	}
	for id, w := range map[string]string{"leftover": "crashed", "current": "live", "history": "parked"} {
		if got, _ := db.Get(id); got.State != w {
			t.Errorf("%s = %s, want %s", id, got.State, w)
		}
	}
	if got, _ := db.Get("leftover"); got.EndedAt != 100_000 {
		t.Errorf("ended_at = %d, want the dead boot's last heartbeat", got.EndedAt)
	}
}

// booted_at recorded under a wrong clock is corrected once the clock is
// right, and a plausible value is never overwritten by later btime drift.
func TestBootedAtCorrection(t *testing.T) {
	db := openTemp(t)
	_, _ = db.ensureBoot(BootInfo{ID: "prev", BootedAt: 1_000}, 1_000_000)
	_, _ = db.ensureBoot(BootInfo{ID: "prev", BootedAt: 1_000}, 5_000_000) // last heartbeat t=5000s

	// New boot first seen with the RTC stuck in the past.
	_, _ = db.ensureBoot(BootInfo{ID: "cur", BootedAt: 10}, 40_000)
	// Heartbeat while still wrong: no plausible value to take yet.
	_, _ = db.ensureBoot(BootInfo{ID: "cur", BootedAt: 12}, 42_000)
	if b, _ := bootRow(t, db, "cur"); b != 10 {
		t.Errorf("took implausible value: %d", b)
	}
	// NTP fixed the clock.
	_, _ = db.ensureBoot(BootInfo{ID: "cur", BootedAt: 5_100}, 5_200_000)
	if b, _ := bootRow(t, db, "cur"); b != 5_100 {
		t.Errorf("booted_at = %d, want corrected 5100", b)
	}
	// Later drift (suspend, clock steps) must not move a plausible value.
	_, _ = db.ensureBoot(BootInfo{ID: "cur", BootedAt: 9_000}, 9_500_000)
	if b, _ := bootRow(t, db, "cur"); b != 5_100 {
		t.Errorf("booted_at drifted to %d", b)
	}
}
