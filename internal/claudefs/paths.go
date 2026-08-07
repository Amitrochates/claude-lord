// Package claudefs isolates every piece of knowledge about Claude Code's
// on-disk layout.
//
// EVERYTHING HERE READS UNDOCUMENTED INTERNAL STRUCTURE. Formats can change in
// any Claude Code release. Two rules keep that survivable:
//
//  1. No other package may know a filename, directory layout, or JSON field
//     name. If a format changes, this package is the only thing to fix.
//  2. Parse permissively — decode into maps rather than rigid structs, skip
//     unknown record types silently, tolerate missing fields and malformed
//     trailing lines. A format addition must never be an error.
package claudefs

import (
	"os"
	"path/filepath"
)

// Root is ~/.claude (override with CLAUDE_DIR, mainly for tests).
func Root() string {
	if d := os.Getenv("CLAUDE_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".claude"
	}
	return filepath.Join(home, ".claude")
}

// RegistryDir holds one <PID>.json per RUNNING session. Entries are deleted
// when the process dies, which is precisely why the ledger has to exist.
func RegistryDir() string { return filepath.Join(Root(), "sessions") }

// ProjectsDir holds <slugified-cwd>/<sessionId>.jsonl transcripts.
//
// The slug is LOSSY: both '/' and '.' map to '-', so it cannot be decoded back
// into a path. Never reconstruct a cwd from a directory name — read the `cwd`
// field out of a transcript record, or take `project` from history.jsonl.
func ProjectsDir() string { return filepath.Join(Root(), "projects") }

// HistoryPath is an append-only {timestamp, project, sessionId} log, one entry
// per user prompt. It survives reboots, which makes it the only durable record
// of sessions that predate this tool's installation.
func HistoryPath() string { return filepath.Join(Root(), "history.jsonl") }

// ClaudeBinary resolves the real executable.
//
// Users commonly define a shell function or alias named `claude` that wraps the
// real binary (adding flags, or refusing to start outside a git repo). Exec'ing
// this path directly bypasses the shell entirely, which is what we want —
// routing through `sh -c` would pick up the wrapper instead.
//
// Override with CLAUDE_BIN if the binary lives somewhere unusual.
func ClaudeBinary() string {
	if p := os.Getenv("CLAUDE_BIN"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err == nil {
		cand := filepath.Join(home, ".local", "bin", "claude")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "claude" // fall back to PATH lookup
}
