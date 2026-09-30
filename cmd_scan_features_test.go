package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/workspace"
)

func TestMapFeatures(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	wt := filepath.Join(root, "repo", ".claude", "worktrees", "feat")
	if err := os.MkdirAll(filepath.Join(wt, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "ws", "feat")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(wt, filepath.Join(ws, "app")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".sesh"), []byte("feature=feat\ntask=T-9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_LORD_WORKSPACES", filepath.Join(root, "ws"))
	t.Setenv("CLAUDE_LORD_WORKSPACE_MARKER", "")

	db := openTempLedger(t)
	for id, cwd := range map[string]string{
		"in":      filepath.Join(wt, "sub"),
		"via-ws":  filepath.Join(ws, "app"), // symlinked spelling of the same dir
		"outside": filepath.Join(root, "repo"),
		"gone":    filepath.Join(root, "elsewhere", "deleted"),
	} {
		if err := db.Touch(ledger.Session{SessionID: id, Cwd: cwd, State: "ended", Origin: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	// A session from a workspace that has since been removed keeps its link.
	if err := db.SetFeature("gone", "old-feature", "T-1"); err != nil {
		t.Fatal(err)
	}

	mapFeatures(db, false)

	for id, want := range map[string][2]string{
		"in": {"feat", "T-9"}, "via-ws": {"feat", "T-9"},
		"outside": {"", ""}, "gone": {"old-feature", "T-1"},
	} {
		s, err := db.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if s.Feature != want[0] || s.Task != want[1] {
			t.Errorf("%s = %q/%q, want %v", id, s.Feature, s.Task, want)
		}
	}

	// Second run: nothing differs, nothing to write.
	all, _ := db.ListWith(ledger.ListOpts{IncludeArchived: true})
	m, _ := workspace.FromEnv()
	if got := featureUpdates(m, all); len(got) != 0 {
		t.Errorf("idempotent run wants to write %v", got)
	}
}
