// claude-lord — a durable work ledger and restore flow for Claude Code sessions.
//
// The problem: Claude Code's live session registry deletes entries when a
// process dies, so a force reboot destroys the record of what was running.
// Transcripts survive, but nothing says which sessions to restore. This tool
// keeps that record.
package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

const usage = `claude-lord — keep track of parallel Claude Code sessions

  claude-lord                          interactive picker (grouped by repo)
  claude-lord ui [state]                same, pre-filtered (live|crashed|parked)
  claude-lord restore --last-crash     list sessions lost to the last reboot
  claude-lord restore <n>              cd + resume that session
  claude-lord restore --last-crash --print
                                       emit a paste-able restore script
  claude-lord list [state]             list tracked sessions
  claude-lord scan [-v]                reconcile ledger against reality
  claude-lord backfill [-v]            seed the ledger from existing history
  claude-lord hook                     hook entrypoint (reads JSON on stdin)
  claude-lord busy <path> [--json]     live sessions at/below path (exit 1 if any)
  claude-lord doctor                   verify assumptions about Claude Code's layout
  claude-lord mark-clean-shutdown      record a deliberate shutdown
  claude-lord unmark-clean-shutdown    revoke it (user manager restarted, e.g. after logout)
`

func main() { os.Exit(run()) }

func run() int {
	// No arguments launches the interactive picker — the common case.
	if len(os.Args) < 2 {
		return cmdTUI("")
	}
	args := os.Args[2:]
	verbose := hasFlag(args, "-v") || hasFlag(args, "--verbose")

	switch os.Args[1] {
	case "ui":
		state := ""
		if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
			state = args[0]
		}
		return cmdTUI(state)
	case "hook":
		return cmdHook(args)
	case "scan":
		return cmdScan(verbose)
	case "backfill":
		return cmdBackfill(verbose)
	case "restore":
		return cmdRestore(args)
	case "list":
		return cmdList(args)
	case "busy":
		return cmdBusy(args)
	case "doctor":
		return cmdDoctor()
	case "mark-clean-shutdown", "unmark-clean-shutdown":
		db, err := ledger.Open(ledger.DefaultPath())
		if err != nil {
			return 1
		}
		defer db.Close()
		mark := db.MarkCleanShutdown
		if os.Args[1] == "unmark-clean-shutdown" {
			mark = db.UnmarkCleanShutdown
		}
		if err := mark(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "-h", "--help", "help":
		fmt.Print(usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n%s", os.Args[1], usage)
		return 2
	}
}

func cmdList(args []string) int {
	state := ""
	for _, a := range args {
		if a != "" && a[0] != '-' {
			state = a
		}
	}
	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "open ledger:", err)
		return 1
	}
	defer db.Close()

	list, err := db.List(state, 60)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(list) == 0 {
		fmt.Println("ledger is empty. run `claude-lord backfill` first.")
		return 0
	}
	printList(list, false)
	return 0
}

func hasFlag(args []string, f string) bool {
	for _, a := range args {
		if a == f {
			return true
		}
	}
	return false
}

func lookPath(bin string) (string, error) { return exec.LookPath(bin) }
