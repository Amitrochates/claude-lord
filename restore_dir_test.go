package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/workspace"
)

// Layout:
//
//	app/                         main checkout of repo "app"
//	app/wt/new-feat/web          the recreated worktree (with a web/ subdir)
//	lib/wt/new-feat              another repo's member of the same workspace
//	ws/feat/{lib,app}            workspace; lib first so a wrong-repo match would win
//	(app/wt/old-feat, deleted)   where the session originally ran
func TestResolveResumeDir(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	p := func(rel string) string { return filepath.Join(root, rel) }
	for _, d := range []string{"app", "app/wt/new-feat/web", "lib/wt/new-feat", "ws/feat", "other"} {
		if err := os.MkdirAll(p(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(p("lib/wt/new-feat"), p("ws/feat/a-lib")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p("app/wt/new-feat"), p("ws/feat/b-app")); err != nil {
		t.Fatal(err)
	}
	m, _ := workspace.Load([]string{p("ws")}, ".sesh")
	rootOf := func(dir string) string {
		switch {
		case workspace.Within(dir, p("app")):
			return p("app")
		case workspace.Within(dir, p("lib")):
			return p("lib")
		}
		return ""
	}

	old := p("app/wt/old-feat")
	wtSession := ledger.Session{
		SessionID: "abcdef123456", RepoRoot: p("app"), WorktreeRoot: old,
		IsWorktree: true, Branch: "feat/x", Feature: "feat",
	}
	with := func(f func(*ledger.Session)) ledger.Session {
		s := wtSession
		f(&s)
		return s
	}

	for _, tc := range []struct {
		name     string
		s        ledger.Session
		wantDir  string
		wantNote string // substring; "" means the note must be empty
		wantErr  bool
	}{
		{name: "cwd exists", s: with(func(s *ledger.Session) { s.Cwd = p("other") }),
			wantDir: p("other")},
		{name: "recreated worktree, offset kept",
			s:       with(func(s *ledger.Session) { s.Cwd = filepath.Join(old, "web") }),
			wantDir: p("app/wt/new-feat/web"), wantNote: `feature "feat"`},
		{name: "recreated worktree, offset gone",
			s:       with(func(s *ledger.Session) { s.Cwd = filepath.Join(old, "api") }),
			wantDir: p("app/wt/new-feat"), wantNote: "subdirectory api no longer exists"},
		{name: "worktree root",
			s:       with(func(s *ledger.Session) { s.Cwd = old }),
			wantDir: p("app/wt/new-feat"), wantNote: "is gone; resuming in"},
		{name: "no feature falls back to main checkout",
			s:       with(func(s *ledger.Session) { s.Cwd = old; s.Feature = "" }),
			wantDir: p("app"), wantNote: "WARNING"},
		{name: "feature with no same-repo member falls back",
			s: with(func(s *ledger.Session) {
				s.Cwd = old
				s.Feature = "unknown"
			}),
			wantDir: p("app"), wantNote: "not branch feat/x"},
		{name: "main-checkout session with its repo gone",
			s:       ledger.Session{SessionID: "abcdef123456", Cwd: p("gone/sub"), RepoRoot: p("gone")},
			wantErr: true},
		{name: "worktree whose repo is gone too",
			s: with(func(s *ledger.Session) {
				s.Cwd = p("zzz/wt/x")
				s.RepoRoot = p("zzz")
				s.WorktreeRoot = p("zzz/wt/x")
			}),
			wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, note, err := resolveResumeDirWith(tc.s, m, rootOf)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
			if dir != tc.wantDir {
				t.Errorf("dir = %s, want %s", dir, tc.wantDir)
			}
			if (tc.wantNote == "") != (note == "") || !strings.Contains(note, tc.wantNote) {
				t.Errorf("note = %q, want containing %q", note, tc.wantNote)
			}
		})
	}
}
