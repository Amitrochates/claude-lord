package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/repo"
	"github.com/Amitrochates/claude-lord/internal/workspace"
)

// resolveResumeDir picks the directory to run `claude --resume` from.
//
// Usually that is simply the recorded cwd. When it is gone — a worktree
// removed after its PR merged, then maybe recreated elsewhere to address
// review — it tries, in order:
//
//  1. a workspace that currently maps the session's feature and has a member
//     checkout of the same repository: the recreated worktree, plus the same
//     subdirectory offset the session was in, if that still exists;
//  2. for a worktree session, the repository's main checkout, with a warning:
//     the conversation resumes but the files on disk are not the branch it
//     was working on.
//
// Resuming from a directory other than the original relies on Claude Code
// finding the transcript elsewhere: since v2.1.223 `--resume <id>` searches
// the current project and its worktrees, then every other project, and
// resolves when exactly one holds the transcript. Older versions search only
// the first two, which still covers case 2 and a recreated worktree of the
// same repository in case 1.
//
// note is empty for the normal case and otherwise says what was substituted;
// callers show it before handing over the terminal.
func resolveResumeDir(s ledger.Session) (dir string, note string, err error) {
	if isDir(s.Cwd) {
		return s.Cwd, "", nil
	}
	m, _ := workspace.FromEnv()
	return resolveResumeDirWith(s, m, repoRootOf)
}

// repoRootOf is a variable so tests need no real git repositories.
var repoRootOf = func(dir string) string { return repo.Resolve(dir).RepoRoot }

func resolveResumeDirWith(s ledger.Session, m *workspace.Map, rootOf func(string) string) (string, string, error) {
	if isDir(s.Cwd) {
		return s.Cwd, "", nil
	}
	if s.RepoRoot != "" {
		want := workspace.Resolve(s.RepoRoot)
		for _, cand := range m.Members(s.Feature) {
			if !isDir(cand) || workspace.Resolve(rootOf(cand)) != want {
				continue
			}
			dir, sub := withOffset(cand, s)
			note := fmt.Sprintf("%s is gone; resuming in %s, the %s worktree of feature %q",
				s.Cwd, dir, baseName(s.RepoRoot), s.Feature)
			if sub != "" && dir == cand {
				note += fmt.Sprintf(" (subdirectory %s no longer exists there)", sub)
			}
			return dir, note, nil
		}
	}
	if s.IsWorktree && s.RepoRoot != "" && isDir(s.RepoRoot) {
		note := fmt.Sprintf("WARNING: worktree %s is gone and nothing recreates it; resuming from the main checkout %s",
			s.Cwd, s.RepoRoot)
		if s.Branch != "" && s.Branch != "HEAD" {
			note += fmt.Sprintf(" — its files are not branch %s", s.Branch)
		}
		return s.RepoRoot, note, nil
	}
	return "", "", errors.New(missingCwdHint(s))
}

// withOffset re-applies the session's position inside its old worktree to a
// new checkout: a session started in <wt>/web resumes in <new>/web. Returns
// the offset it wanted even when it could not use it, for the note.
func withOffset(cand string, s ledger.Session) (dir, offset string) {
	base := s.WorktreeRoot
	if base == "" {
		base = s.RepoRoot
	}
	if base == "" || !workspace.Within(s.Cwd, base) {
		return cand, ""
	}
	rel, err := filepath.Rel(base, s.Cwd)
	if err != nil || rel == "." {
		return cand, ""
	}
	if p := filepath.Join(cand, rel); isDir(p) {
		return p, rel
	}
	return cand, rel
}

func isDir(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
