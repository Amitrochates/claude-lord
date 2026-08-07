// Package repo maps a working directory to its git repository and worktree.
package repo

import (
	"os"
	"os/exec"
	"strings"
)

// Info describes the git context of a session's cwd.
type Info struct {
	RepoRoot     string // main worktree root — the grouping key
	WorktreeRoot string // this checkout's root; == RepoRoot for the main worktree
	Branch       string
	IsWorktree   bool
	Exists       bool // cwd still present on disk
}

// Resolve determines the repo/worktree for a directory.
//
// This is deliberately a pure git question. Do NOT pattern-match on
// ".claude/worktrees/" — that layout is a convention of the user's tooling,
// not a guarantee, and git already answers this correctly for bare repos,
// submodules, and custom $GIT_DIR setups.
//
// Costs three subprocess spawns, so callers must resolve once at write time
// and persist the result. Doing this per-row at render time would mean
// hundreds of forks per launch.
func Resolve(cwd string) Info {
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return Info{Exists: false}
	}
	info := Info{Exists: true}

	// --path-format=absolute is essential: without it git returns a RELATIVE
	// ".git" when run from the main worktree, which breaks the comparison below.
	common, ok := git(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if !ok {
		return info // not a git dir; still a valid session location
	}
	top, ok := git(cwd, "rev-parse", "--show-toplevel")
	if !ok {
		return info
	}

	info.RepoRoot = strings.TrimSuffix(strings.TrimSuffix(common, "/"), "/.git")
	info.WorktreeRoot = top
	info.IsWorktree = info.RepoRoot != info.WorktreeRoot
	info.Branch, _ = git(cwd, "rev-parse", "--abbrev-ref", "HEAD")
	return info
}

func git(dir string, args ...string) (string, bool) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stderr = nil
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	s := strings.TrimSpace(string(out))
	return s, s != ""
}
