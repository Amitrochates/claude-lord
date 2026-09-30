package ledger

import (
	"strings"
	"testing"
)

// is_worktree must survive writers that never resolved git, and follow the
// roots when a writer did.
func TestTouchPreservesIsWorktree(t *testing.T) {
	const main, wt = "/r/app", "/r/app/.claude/worktrees/sync"
	cases := []struct {
		name   string
		second Session // applied on top of a resolved worktree row
		want   bool
	}{
		{"hook: cwd only", Session{Cwd: wt, State: "live", Origin: "hook"}, true},
		{"enricher: title only", Session{Title: "t", State: "live", Origin: "transcript"}, true},
		{"scan: branch refresh only", Session{Branch: "b", State: "live", Origin: "registry"}, true},
		{"resolved as main checkout", Session{RepoRoot: main, WorktreeRoot: main, State: "live", Origin: "registry"}, false},
		// Roots win over a contradictory flag: the flag is derived, not data.
		{"flag contradicts roots", Session{RepoRoot: main, WorktreeRoot: wt, IsWorktree: false, State: "live", Origin: "registry"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := openTemp(t)
			if err := db.Touch(Session{SessionID: "s", Cwd: wt, RepoRoot: main, WorktreeRoot: wt,
				IsWorktree: true, State: "live", Origin: "registry"}); err != nil {
				t.Fatal(err)
			}
			c.second.SessionID = "s"
			if err := db.Touch(c.second); err != nil {
				t.Fatal(err)
			}
			got, _ := db.Get("s")
			if got.IsWorktree != c.want {
				t.Errorf("is_worktree = %v, want %v", got.IsWorktree, c.want)
			}
		})
	}
}

// A hook knows no pid; its write must not erase the scan's.
func TestTouchKeepsPIDWhenCallerHasNone(t *testing.T) {
	db := openTemp(t)
	_ = db.Touch(Session{SessionID: "s", Cwd: "/x", State: "live", Origin: "registry", PID: 42, ProcStart: "999"})
	_ = db.Touch(Session{SessionID: "s", Cwd: "/x", State: "live", Origin: "hook"})
	got, _ := db.Get("s")
	if got.PID != 42 || got.ProcStart != "999" {
		t.Errorf("pid/procStart = %d/%q, want 42/999", got.PID, got.ProcStart)
	}
	_ = db.Touch(Session{SessionID: "s", Cwd: "/x", State: "live", Origin: "registry", PID: 7, ProcStart: "1"})
	got, _ = db.Get("s")
	if got.PID != 7 || got.ProcStart != "1" {
		t.Errorf("new pid not taken: %d/%q", got.PID, got.ProcStart)
	}
}

func TestRepairWorktreeFlags(t *testing.T) {
	db := openTemp(t)
	_ = db.Touch(Session{SessionID: "wt", Cwd: "/a/w", RepoRoot: "/a", WorktreeRoot: "/a/w", State: "ended", Origin: "t"})
	_ = db.Touch(Session{SessionID: "main", Cwd: "/a", RepoRoot: "/a", WorktreeRoot: "/a", State: "ended", Origin: "t"})
	_ = db.Touch(Session{SessionID: "nogit", Cwd: "/n", State: "ended", Origin: "t"})
	// Simulate the pre-fix clobber and a stray wrong 1.
	_, _ = db.sql.Exec(`UPDATE sessions SET is_worktree = CASE session_id WHEN 'nogit' THEN 1 ELSE 0 END`)

	n, err := db.RepairWorktreeFlags()
	if err != nil || n != 2 {
		t.Fatalf("repaired %d (%v), want 2", n, err)
	}
	for id, want := range map[string]bool{"wt": true, "main": false, "nogit": false} {
		if got, _ := db.Get(id); got.IsWorktree != want {
			t.Errorf("%s: is_worktree = %v, want %v", id, got.IsWorktree, want)
		}
	}
	if n, _ := db.RepairWorktreeFlags(); n != 0 {
		t.Errorf("second repair touched %d rows, want 0 (must be idempotent)", n)
	}
}

func TestIsEphemeral(t *testing.T) {
	pre := []string{"/tmp", "/var/scratch/"}
	cases := []struct {
		cwd  string
		want bool
	}{
		{"/tmp", true},
		{"/tmp/claude-1000/-home-x/abc/scratchpad/fixture", true},
		{"/tmpfoo/project", false}, // component match, not string match
		{"/var/scratch/x", true},
		{"/home/u/tmp", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsEphemeral(c.cwd, pre); got != c.want {
			t.Errorf("IsEphemeral(%q) = %v, want %v", c.cwd, got, c.want)
		}
	}
}

func TestIgnorePrefixesEnv(t *testing.T) {
	t.Setenv("CLAUDE_LORD_IGNORE", "/a:: /b/ ")
	if got := strings.Join(IgnorePrefixes(), ","); got != "/a,/b" {
		t.Errorf("prefixes = %q", got)
	}
	t.Setenv("CLAUDE_LORD_IGNORE", "")
	if got := IgnorePrefixes(); len(got) != 0 {
		t.Errorf("empty override should ignore nothing, got %v", got)
	}
}

func TestMarkEphemeral(t *testing.T) {
	db := openTemp(t)
	for id, cwd := range map[string]string{
		"fix": "/tmp/x/scratchpad", "exact": "/tmp", "real": "/home/u/p", "lookalike": "/tmp_x/p",
	} {
		_ = db.Touch(Session{SessionID: id, Cwd: cwd, State: "live", Origin: "t"})
	}
	n, err := db.MarkEphemeral([]string{"/tmp"})
	if err != nil || n != 2 {
		t.Fatalf("marked %d (%v), want 2", n, err)
	}
	for id, want := range map[string]string{"fix": "ended/ephemeral", "exact": "ended/ephemeral",
		"real": "live/", "lookalike": "live/"} {
		got, _ := db.Get(id)
		if s := got.State + "/" + got.EndReason; s != want {
			t.Errorf("%s = %s, want %s", id, s, want)
		}
	}
	// A later writer flipping it live again is re-settled; otherwise a no-op.
	_ = db.Touch(Session{SessionID: "fix", State: "live", Origin: "hook"})
	if n, _ := db.MarkEphemeral([]string{"/tmp"}); n != 1 {
		t.Errorf("re-settle marked %d, want 1", n)
	}
	if n, _ := db.MarkEphemeral([]string{"/tmp"}); n != 0 {
		t.Errorf("steady state marked %d, want 0", n)
	}
}
