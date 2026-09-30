package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Amitrochates/claude-lord/internal/claudefs"
)

func TestBusyTargetsAndSessions(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	p := func(rel string) string { return filepath.Join(root, rel) }
	for _, d := range []string{"wt/feat/sub", "wt/feat-b", "wt/other", "ws/feat"} {
		if err := os.MkdirAll(p(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(p("wt/feat"), p("ws/feat/app")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p("nowhere"), p("ws/feat/dangling")); err != nil {
		t.Fatal(err)
	}
	live := []claudefs.LiveSession{
		{SessionID: "in-sub", Cwd: p("wt/feat/sub")},
		{SessionID: "via-link", Cwd: p("ws/feat/app")}, // symlinked spelling
		{SessionID: "prefix-only", Cwd: p("wt/feat-b")},
		{SessionID: "other", Cwd: p("wt/other")},
	}
	ids := func(ls []claudefs.LiveSession) string {
		var s []string
		for _, l := range ls {
			s = append(s, l.SessionID)
		}
		return strings.Join(s, ",")
	}
	for _, tc := range []struct{ path, want string }{
		{"wt/feat", "in-sub,via-link"},
		{"wt/feat/sub", "in-sub"},
		{"ws/feat", "in-sub,via-link"}, // workspace dir: follows its member links
		{"wt/other", "other"},
		{"wt/none", ""},
	} {
		got := ids(busySessions(live, busyTargets(p(tc.path))))
		if got != tc.want {
			t.Errorf("busy %s = %q, want %q", tc.path, got, tc.want)
		}
	}
}

// End to end against a fake registry holding this test process: liveness is
// checked against /proc (pid AND start time), so a stale entry with a reused
// pid does not count.
func TestCmdBusyExitCodes(t *testing.T) {
	claude := t.TempDir()
	if err := os.MkdirAll(filepath.Join(claude, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Skip("no procfs")
	}
	s := string(stat)
	start := strings.Fields(s[strings.LastIndex(s, ")")+1:])[19]
	work, _ := filepath.EvalSymlinks(t.TempDir())
	write := func(name, id, procStart string) {
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"procStart":%q,"status":"busy"}`,
			os.Getpid(), id, work, procStart)
		if err := os.WriteFile(filepath.Join(claude, "sessions", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.json", "stale-pid-reuse", "1")
	t.Setenv("CLAUDE_DIR", claude)
	t.Setenv("CLAUDE_LORD_DB", filepath.Join(t.TempDir(), "absent.db"))

	if got := cmdBusy([]string{work}); got != 0 {
		t.Errorf("stale entry only: exit %d, want 0", got)
	}
	write("b.json", "real-session", start)
	if got := cmdBusy([]string{work, "--json"}); got != 1 {
		t.Errorf("live entry: exit %d, want 1", got)
	}
	if got := cmdBusy([]string{t.TempDir()}); got != 0 {
		t.Errorf("elsewhere: exit %d, want 0", got)
	}
	if got := cmdBusy(nil); got != 2 {
		t.Errorf("no path: exit %d, want 2", got)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(os.Getenv("CLAUDE_LORD_DB")), "absent.db")); err == nil {
		t.Error("busy created a ledger")
	}
}
