package main

import (
	"errors"
	"os"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// STUB — feat/usability-integrations ships the real resolveResumeDir in this
// same file (workspace-aware substitution for a vanished cwd). This copy only
// exists so the TUI branch compiles against the same signature; on merge,
// take the integrations version wholesale.
func resolveResumeDir(s ledger.Session) (dir string, note string, err error) {
	if st, e := os.Stat(s.Cwd); e == nil && st.IsDir() {
		return s.Cwd, "", nil
	}
	return "", "", errors.New(missingCwdHint(s))
}
