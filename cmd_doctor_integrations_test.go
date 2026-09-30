package main

import (
	"path/filepath"
	"testing"
)

// gh trouble is never a failure; a configured workspace root that does not
// exist is.
func TestDoctorIntegrations(t *testing.T) {
	db := openTempLedger(t)
	for _, tc := range []struct {
		name, gh, ghBin, workspaces string
		wantFails                   int
	}{
		{name: "all off", gh: "0"},
		{name: "gh missing is a warning", ghBin: "/nonexistent/gh"},
		{name: "workspace root exists", gh: "0", workspaces: t.TempDir()},
		{name: "workspace root missing", gh: "0",
			workspaces: t.TempDir() + ":" + filepath.Join(t.TempDir(), "nope"), wantFails: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CLAUDE_LORD_GH", tc.gh)
			t.Setenv("CLAUDE_LORD_GH_BIN", tc.ghBin)
			t.Setenv("CLAUDE_LORD_WORKSPACES", tc.workspaces)
			fails := 0
			doctorIntegrations(db, func(_ string, ok bool, _ string) {
				if !ok {
					fails++
				}
			})
			if fails != tc.wantFails {
				t.Errorf("fails = %d, want %d", fails, tc.wantFails)
			}
		})
	}
}
