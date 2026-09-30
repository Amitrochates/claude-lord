package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// Curation from the command line: the same writes the picker's R/n/d/a keys
// make, for scripts and for when the picker is not open. Every id argument is
// a prefix resolved by ledger.ResolveID, so the 8 characters `list` shows are
// enough, and an ambiguous prefix fails loudly rather than picking one.

func cmdRename(args []string) int {
	return withDB(func(db *ledger.DB) int { return runRename(db, args, os.Stdout, os.Stderr) })
}

func runRename(db *ledger.DB, args []string, out, errw io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(errw, `usage: claude-lord rename <id-prefix> <title...>   ("" restores the AI title)`)
		return 2
	}
	id, err := db.ResolveID(args[0])
	if err != nil {
		fmt.Fprintln(errw, "claude-lord:", err)
		return 1
	}
	title := strings.Join(args[1:], " ")
	if err := db.SetUserTitle(id, title); err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	s, err := db.Get(id)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	fmt.Fprintf(out, "%s  %s\n", id[:min(8, len(id))], s.DisplayTitle())
	return 0
}

func cmdNote(args []string) int {
	return withDB(func(db *ledger.DB) int { return runNote(db, args, os.Stdin, os.Stdout, os.Stderr) })
}

// runNote replaces a session's note. "-" reads it from stdin, so a multi-line
// note can come from a file or a heredoc; no text at all clears it.
func runNote(db *ledger.DB, args []string, in io.Reader, out, errw io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(errw, "usage: claude-lord note <id-prefix> <text...>   (- reads stdin; no text clears)")
		return 2
	}
	id, err := db.ResolveID(args[0])
	if err != nil {
		fmt.Fprintln(errw, "claude-lord:", err)
		return 1
	}
	text := strings.Join(args[1:], " ")
	if len(args) == 2 && args[1] == "-" {
		b, err := io.ReadAll(in)
		if err != nil {
			fmt.Fprintln(errw, "read stdin:", err)
			return 1
		}
		text = string(b)
	}
	if err := db.SetNote(id, text); err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	if strings.TrimSpace(text) == "" {
		fmt.Fprintf(out, "%s  note cleared\n", id[:min(8, len(id))])
	} else {
		fmt.Fprintf(out, "%s  note saved\n", id[:min(8, len(id))])
	}
	return 0
}

// cmdFlag handles done, undone, archive and unarchive.
func cmdFlag(verb string, args []string) int {
	return withDB(func(db *ledger.DB) int { return runFlag(db, verb, args, os.Stdout, os.Stderr) })
}

// runFlag resolves every id before writing any: a typo in the fifth of five
// ids must not leave the first four changed and the user guessing which.
func runFlag(db *ledger.DB, verb string, args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(errw, "usage: claude-lord %s <id-prefix>...\n", verb)
		return 2
	}
	var ids []string
	failed := false
	for _, a := range args {
		id, err := db.ResolveID(a)
		if err != nil {
			fmt.Fprintln(errw, "claude-lord:", err)
			failed = true
			continue
		}
		ids = append(ids, id)
	}
	if failed {
		fmt.Fprintln(errw, "nothing changed.")
		return 1
	}

	var err error
	switch verb {
	case "done":
		err = db.SetDone(ids, true)
	case "undone":
		err = db.SetDone(ids, false)
	case "archive":
		err = db.SetArchived(ids, true)
	case "unarchive":
		err = db.SetArchived(ids, false)
	default:
		err = fmt.Errorf("unknown action %q", verb)
	}
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	past := map[string]string{"done": "marked done", "undone": "marked not done",
		"archive": "archived", "unarchive": "unarchived"}[verb]
	fmt.Fprintf(out, "%s %d session%s\n", past, len(ids), plural(len(ids)))
	return 0
}
