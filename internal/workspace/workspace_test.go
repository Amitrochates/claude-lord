package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMarker(t *testing.T) {
	in := `feature=2h-check
primary=node
# comment
task = T-038
member=node:/r/bcp:staging
member=orch:/r/orch:staging
garbage line
=novalue
`
	got := ParseMarker(strings.NewReader(in))
	for k, want := range map[string]string{
		"feature": "2h-check", "task": "T-038", "member": "node:/r/bcp:staging", "primary": "node",
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	if _, ok := got[""]; ok {
		t.Error("empty key kept")
	}
}

func TestWithin(t *testing.T) {
	for _, tc := range []struct {
		path, dir string
		want      bool
	}{
		{"/a/foo", "/a/foo", true},
		{"/a/foo/sub/x", "/a/foo", true},
		{"/a/foo/", "/a/foo/", true},
		{"/a/foo-bar", "/a/foo", false},
		{"/a", "/a/foo", false},
		{"/anything", "/", true},
		{"/a", "", false},
	} {
		if got := Within(tc.path, tc.dir); got != tc.want {
			t.Errorf("Within(%q,%q) = %v", tc.path, tc.dir, got)
		}
	}
}

// fixture builds, under a temp dir:
//
//	repos/app/wt/feat-a         real worktree dir
//	repos/app/wt/feat-a/nested  a second workspace's member, inside the first
//	repos/lib/wt/feat-a         real
//	ws/feat-a/{app,lib}         symlinks, .sesh with feature/task
//	ws/renamed-dir/app          symlink, marker overrides feature name
//	ws/gone/app                 dangling symlink (worktree deleted)
//	ws/plain.txt                ignored
func fixture(t *testing.T) (root string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(p string) string {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	link := func(target, name string) {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := mk("repos/app/wt/feat-a")
	nested := mk("repos/app/wt/feat-a/nested")
	lib := mk("repos/lib/wt/feat-a")
	mk("ws/feat-a/.claude")
	mk("ws/renamed-dir")
	mk("ws/gone")
	link(app, "ws/feat-a/app")
	link(lib, "ws/feat-a/lib")
	write("ws/feat-a/.sesh", "feature=feat-a\ntask=T-1\nmember=app:/x:staging\n")
	link(nested, "ws/renamed-dir/app")
	write("ws/renamed-dir/.sesh", "feature=real-name\n")
	link(filepath.Join(root, "repos/app/wt/deleted"), "ws/gone/app")
	write("ws/plain.txt", "x")
	return root
}

func TestLoadAndLookup(t *testing.T) {
	root := fixture(t)
	m, errs := Load([]string{filepath.Join(root, "ws"), filepath.Join(root, "missing")}, ".sesh")
	if len(errs) != 1 {
		t.Errorf("errs = %v, want exactly the missing root", errs)
	}
	if len(m.Workspaces) != 3 {
		t.Fatalf("workspaces = %d, want 3", len(m.Workspaces))
	}
	for _, tc := range []struct {
		path, feature, task string
		ok                  bool
	}{
		{"repos/app/wt/feat-a", "feat-a", "T-1", true},
		{"repos/app/wt/feat-a/src/deep", "feat-a", "T-1", true},
		{"repos/lib/wt/feat-a", "feat-a", "T-1", true},
		// Longest match wins: nested belongs to the other workspace.
		{"repos/app/wt/feat-a/nested/x", "real-name", "", true},
		// Dangling member still maps the deleted worktree's path.
		{"repos/app/wt/deleted/sub", "gone", "", true},
		// The workspace directory itself.
		{"ws/feat-a", "feat-a", "T-1", true},
		{"repos/app", "", "", false},
		{"repos/app/wt/feat-ab", "", "", false},
	} {
		got, ok := m.Lookup(Resolve(filepath.Join(root, tc.path)))
		if ok != tc.ok || got.Feature != tc.feature || got.Task != tc.task {
			t.Errorf("%s: (%q,%q,%v), want (%q,%q,%v)", tc.path, got.Feature, got.Task, ok,
				tc.feature, tc.task, tc.ok)
		}
	}
	if got := m.Members("feat-a"); len(got) != 2 {
		t.Errorf("members = %v", got)
	}
}

// A path reached through a symlinked parent must match its resolved spelling.
func TestResolveThroughSymlinkedParent(t *testing.T) {
	root := fixture(t)
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(filepath.Join(root, "repos"), alias); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "repos/app/wt/feat-a")
	if got := Resolve(filepath.Join(alias, "app/wt/feat-a")); got != want {
		t.Errorf("existing: %s, want %s", got, want)
	}
	// Does not exist: the existing prefix is still resolved.
	if got := Resolve(filepath.Join(alias, "app/wt/nope/x")); got != filepath.Join(root, "repos/app/wt/nope/x") {
		t.Errorf("missing: %s", got)
	}
}

func TestDirsAndMarkerFromEnv(t *testing.T) {
	t.Setenv("CLAUDE_LORD_WORKSPACES", "")
	t.Setenv("CLAUDE_LORD_WORKSPACE_MARKER", "")
	if Dirs() != nil || Marker() != DefaultMarker {
		t.Errorf("defaults: %v %q", Dirs(), Marker())
	}
	t.Setenv("CLAUDE_LORD_WORKSPACES", "/a: /b ::")
	t.Setenv("CLAUDE_LORD_WORKSPACE_MARKER", ".ws")
	if got := Dirs(); len(got) != 2 || got[1] != "/b" || Marker() != ".ws" {
		t.Errorf("configured: %v %q", got, Marker())
	}
}
