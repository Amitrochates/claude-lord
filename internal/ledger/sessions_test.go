package ledger

import (
	"fmt"
	"testing"
)

// seed inserts n sessions whose last_seen increases with the index, so the
// newest is s<n-1>.
func seed(t *testing.T, db *DB, n int, state string) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := db.Touch(Session{
			SessionID: fmt.Sprintf("s%03d", i), Cwd: "/r", State: state, Origin: "test",
			FirstSeen: int64(1000 + i), LastSeen: int64(1000 + i),
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// The old List silently capped at 100 rows; the 101st session simply was not
// there. ListWith must return everything unless asked otherwise.
func TestListWithHasNoHiddenCap(t *testing.T) {
	db := openTemp(t)
	seed(t, db, 250, "ended")

	for _, tc := range []struct {
		name string
		got  func() ([]Session, error)
		want int
	}{
		{"ListWith zero limit", func() ([]Session, error) { return db.ListWith(ListOpts{}) }, 250},
		{"ListWith explicit limit", func() ([]Session, error) { return db.ListWith(ListOpts{Limit: 7}) }, 7},
		{"List zero limit", func() ([]Session, error) { return db.List("", 0) }, 250},
		{"List limit", func() ([]Session, error) { return db.List("ended", 60) }, 60},
		{"List other state", func() ([]Session, error) { return db.List("live", 0) }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list, err := tc.got()
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != tc.want {
				t.Fatalf("len = %d, want %d", len(list), tc.want)
			}
			if tc.want > 0 && list[0].SessionID != "s249" {
				t.Errorf("first = %s, want newest s249", list[0].SessionID)
			}
		})
	}
}
