package main

import (
	"errors"
	"fmt"
	"io"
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
		printList(os.Stdout, list, lastCrash)
		return 0
	}

	sel, err := restoreTarget(db, list, target)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if printOnly {
		printResumeLine(sel)
		return 0
	}
	return execResume(sel)
}

// restoreTarget resolves what `restore <target>` names. A short number indexes
// the list just printed; anything else is an id prefix, which is global: the
// picker, `list` and `search` all show sessions older than restore's own 40
// rows, and their ids must restore too.
//
// A short id is eight hex characters and can be all digits, so only a number
// shorter than that is a row number.
func restoreTarget(db *ledger.DB, list []ledger.Session, target string) (ledger.Session, error) {
	if n, err := strconv.Atoi(target); err == nil && len(target) < 8 {
		if n >= 1 && n <= len(list) {
			return list[n-1], nil
		}
		return ledger.Session{}, fmt.Errorf("no such session: %s (the list has %d)", target, len(list))
	}
	id, err := db.ResolveID(target)
	switch {
	case errors.Is(err, ledger.ErrAmbiguous):
		return ledger.Session{}, fmt.Errorf("ambiguous session id: %s", target)
	case err != nil:
		return ledger.Session{}, fmt.Errorf("no such session: %s", target)
	}
	return db.Get(id)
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

// printList is restore's own listing: rows numbered for `restore <n>`.
func printList(w io.Writer, list []ledger.Session, crash bool) {
	if crash {
		fmt.Fprintf(w, "%d session(s) lost to the last reboot:\n\n", len(list))
	} else {
		fmt.Fprintf(w, "%d session(s):\n\n", len(list))
	}
	printRows(w, list, func(i int, _ ledger.Session) string { return fmt.Sprintf("%2d", i+1) })
	fmt.Fprintln(w, "restore:  claude-lord restore <n>")
	fmt.Fprintln(w, "script :  claude-lord restore --last-crash --print")
}

// printIDList is `list`'s output. Its rows are a filtered slice of the whole
// ledger, so a row number would index nothing restore knows about; each row
// carries the short id restore resolves globally instead.
func printIDList(w io.Writer, list []ledger.Session) {
	fmt.Fprintf(w, "%d session(s):\n\n", len(list))
	printRows(w, list, func(_ int, s ledger.Session) string { return shortID(s.SessionID) })
	fmt.Fprintln(w, "restore:  claude-lord restore <id>")
}

func printRows(w io.Writer, list []ledger.Session, label func(int, ledger.Session) string) {
	for i, s := range list {
		loc := tildeHome(s.Cwd)
		if s.RepoRoot != "" {
			loc = shortLabel(s)
		}
		lab := label(i, s)
		pad := strings.Repeat(" ", len(lab)+4)
		fmt.Fprintf(w, "  %s  %-9s %-6s %s\n", lab, s.State, age(s.LastSeen), s.DisplayTitle())
		fmt.Fprintf(w, "%s%s", pad, loc)
		// "HEAD" is what git reports for a detached or commit-less checkout —
		// it names no branch, so showing it is just noise.
		if s.Branch != "" && s.Branch != "HEAD" {
			fmt.Fprintf(w, "  [%s]", s.Branch)
		}
		if _, err := os.Stat(s.Cwd); err != nil {
			fmt.Fprintf(w, "  (cwd missing)")
		}
		fmt.Fprintln(w)
		if g := firstLine(s.Goal); g != "" {
			fmt.Fprintf(w, "%s%s\n", pad, g)
		}
		fmt.Fprintln(w)
	}
}

// shortID is the id prefix every command prints and accepts.
func shortID(id string) string { return id[:min(8, len(id))] }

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
