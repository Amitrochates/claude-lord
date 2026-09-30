package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// cmdRestore lists and restores sessions.
//
//	restore --last-crash          list the reboot victims
//	restore --last-crash --print  emit a paste-able script
//	restore <n|session-id>        chdir + exec claude --resume
func cmdRestore(args []string) int {
	var (
		lastCrash bool
		printOnly bool
		target    string
	)
	for _, a := range args {
		switch {
		case a == "--last-crash":
			lastCrash = true
		case a == "--print":
			printOnly = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintln(os.Stderr, "unknown flag:", a)
			return 2
		default:
			target = a
		}
	}

	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "open ledger:", err)
		return 1
	}
	defer db.Close()

	var list []ledger.Session
	if lastCrash {
		list, err = db.CrashSet()
	} else {
		list, err = db.List("", 40)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "query:", err)
		return 1
	}
	if len(list) == 0 {
		if lastCrash {
			fmt.Println("no crashed sessions — nothing was lost to a reboot.")
		} else {
			fmt.Println("ledger is empty. run `claude-lord backfill` first.")
		}
		return 0
	}

	if target == "" {
		if printOnly {
			printScript(list)
			return 0
		}
		printList(list, lastCrash)
		return 0
	}

	sel, ok := pick(list, target)
	if !ok {
		// A number indexes the list just printed, but an id is global: the
		// picker, `list` and `search` all show sessions older than the 40
		// rows above, and their ids must restore too.
		if _, numErr := strconv.Atoi(target); numErr != nil {
			if id, err := db.ResolveID(target); err == nil {
				sel, err = db.Get(id)
				ok = err == nil
			} else if errors.Is(err, ledger.ErrAmbiguous) {
				fmt.Fprintf(os.Stderr, "ambiguous session id: %s\n", target)
				return 1
			}
		}
	}
	if !ok {
		fmt.Fprintf(os.Stderr, "no such session: %s\n", target)
		return 1
	}
	if printOnly {
		printResumeLine(sel)
		return 0
	}
	return execResume(sel)
}

func pick(list []ledger.Session, target string) (ledger.Session, bool) {
	if n, err := strconv.Atoi(target); err == nil {
		if n >= 1 && n <= len(list) {
			return list[n-1], true
		}
		return ledger.Session{}, false
	}
	for _, s := range list {
		if s.SessionID == target || strings.HasPrefix(s.SessionID, target) {
			return s, true
		}
	}
	return ledger.Session{}, false
}

// execResume replaces this process with claude.
//
// exec(2) rather than a subprocess: no orphan parent holding the pty, no double
// signal handling, and Ctrl-C / SIGWINCH route exactly as if the command had
// been typed by hand.
//
// The chdir is to the recorded cwd whenever it exists: that is where the
// session's files are, and before Claude Code v2.1.223 `--resume <id>` only
// searched the current project and its worktrees, failing with "No
// conversation found" anywhere else. When the cwd is gone, resolveResumeDir
// picks a stand-in and says so.
func execResume(s ledger.Session) int {
	dir, note, err := resolveResumeDir(s)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if note != "" {
		fmt.Fprintln(os.Stderr, note)
	}
	if err := syscall.Chdir(dir); err != nil {
		fmt.Fprintln(os.Stderr, "chdir:", err)
		return 1
	}

	// Exec'ing the binary directly deliberately bypasses the shell, and with it
	// any user-defined `claude` function or alias that would otherwise shadow it.
	err = syscall.Exec(claudePath(), []string{"claude", "--resume", s.SessionID}, os.Environ())
	fmt.Fprintln(os.Stderr, "exec:", err)
	return 1
}

// missingCwdHint explains a vanished cwd, and for a worktree says how to get it
// back — a deleted worktree is the usual cause, and the transcript is still
// there waiting for the directory to exist again.
func missingCwdHint(s ledger.Session) string {
	msg := fmt.Sprintf("cwd no longer exists: %s", s.Cwd)
	if s.RepoRoot != "" && s.Branch != "" && s.Branch != "HEAD" {
		msg += fmt.Sprintf("\nlooks like a deleted worktree. to bring it back:\n  git -C %s worktree add %s %s",
			shellQuote(s.RepoRoot), shellQuote(s.Cwd), s.Branch)
	}
	return msg
}

func printList(list []ledger.Session, crash bool) {
	if crash {
		fmt.Printf("%d session(s) lost to the last reboot:\n\n", len(list))
	} else {
		fmt.Printf("%d session(s):\n\n", len(list))
	}
	for i, s := range list {
		loc := tildeHome(s.Cwd)
		if s.RepoRoot != "" {
			loc = shortLabel(s)
		}
		fmt.Printf("  %2d  %-9s %-6s %s\n", i+1, s.State, age(s.LastSeen), s.DisplayTitle())
		fmt.Printf("      %s", loc)
		// "HEAD" is what git reports for a detached or commit-less checkout —
		// it names no branch, so showing it is just noise.
		if s.Branch != "" && s.Branch != "HEAD" {
			fmt.Printf("  [%s]", s.Branch)
		}
		if _, err := os.Stat(s.Cwd); err != nil {
			fmt.Printf("  (cwd missing)")
		}
		fmt.Println()
		if g := firstLine(s.Goal); g != "" {
			fmt.Printf("      %s\n", g)
		}
		fmt.Println()
	}
	fmt.Println("restore:  claude-lord restore <n>")
	fmt.Println("script :  claude-lord restore --last-crash --print")
}

func printScript(list []ledger.Session) {
	fmt.Println("#!/usr/bin/env bash")
	fmt.Println("# Each line needs its own terminal — `claude --resume` is interactive.")
	fmt.Println("# Run them in separate windows, or install tmux for one-shot bulk restore.")
	fmt.Println()
	for _, s := range list {
		if t := s.DisplayTitle(); t != "" {
			fmt.Printf("# %s\n", t)
		}
		printResumeLine(s)
		fmt.Println()
	}
}

// printResumeLine emits one paste-able resume command, from the stand-in
// directory if the recorded one is gone — commented out if there is none, so
// a pasted script skips it rather than failing halfway.
func printResumeLine(s ledger.Session) {
	dir, note, err := resolveResumeDir(s)
	if err != nil {
		fmt.Printf("# cannot restore %s: cwd %s is gone\n# cd %s && claude --resume %s\n",
			s.SessionID[:min(8, len(s.SessionID))], s.Cwd, shellQuote(s.Cwd), s.SessionID)
		return
	}
	if note != "" {
		fmt.Printf("# %s\n", note)
	}
	fmt.Printf("cd %s && claude --resume %s\n", shellQuote(dir), s.SessionID)
}

func shortLabel(s ledger.Session) string {
	base := baseName(s.RepoRoot)
	if s.IsWorktree {
		return base + "/" + baseName(s.WorktreeRoot)
	}
	return base
}

// tildeHome shortens $HOME to ~ so paths fit on one line.
func tildeHome(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || !strings.HasPrefix(p, home) {
		return p
	}
	return "~" + p[len(home):]
}

func baseName(p string) string {
	p = strings.TrimSuffix(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 110 {
		s = s[:109] + "…"
	}
	return s
}

func age(ms int64) string {
	if ms == 0 {
		return "?"
	}
	d := time.Since(time.UnixMilli(ms))
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// shellQuote single-quotes a path for safe pasting.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
