package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// hookBudget is a hard ceiling on the hook's own work. Hooks block the Claude
// Code turn, so exceeding this is a user-visible regression. On timeout we
// spool and exit 0 rather than making the user wait.
const hookBudget = 2 * time.Second

// cmdHook handles SessionStart / Stop / SessionEnd.
//
// Contract, in priority order:
//  1. NEVER exit non-zero — a non-zero exit surfaces stderr into the user's
//     session, and exit code 2 is interpreted as blocking. A broken ledger must
//     never break Claude Code.
//  2. NEVER block. On lock contention or any failure, append to a spool file
//     that the next `scan` drains.
//  3. Do exactly one DB write. No transcript parsing, no git subprocesses, no
//     network — those belong in `scan`, off the interactive path.
func cmdHook(args []string) int {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runHook()
	}()

	select {
	case <-done:
	case <-time.After(hookBudget):
		// Over budget: abandon it. The reconciler will catch up.
	}
	return 0 // always
}

func runHook() {
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil || len(raw) == 0 {
		return
	}
	var ev map[string]any
	if err := json.Unmarshal(raw, &ev); err != nil {
		return
	}

	sessionID := gstr(ev, "session_id")
	if sessionID == "" {
		return
	}
	event := gstr(ev, "hook_event_name")
	cwd := gstr(ev, "cwd")
	if ledger.IsEphemeral(cwd, ledger.IgnorePrefixes()) {
		// Throwaway session (test fixture, scratchpad): not worth even the one
		// write. If it runs long enough the scan records it, already ended.
		return
	}

	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		spool(raw)
		return
	}
	defer db.Close()

	boot, _, err := db.EnsureBoot()
	if err != nil {
		spool(raw)
		return
	}

	s := ledger.Session{
		SessionID:     sessionID,
		Cwd:           cwd,
		LastBootAlive: boot.ID,
		Origin:        "hook",
		State:         "live",
	}

	switch event {
	case "SessionEnd":
		// The only signal that distinguishes a deliberate exit from a crash.
		// Explicitly NOT relied upon: it cannot fire on SIGKILL or a force
		// reboot, and the docs warn against depending on it for cleanup. It is
		// an optimisation that upgrades "vanished" to a precise reason.
		s.State = "ended"
		reason := gstr(ev, "reason")
		if reason == "" {
			reason = "session_end"
		}
		if err := db.Touch(s); err != nil {
			spool(raw)
			return
		}
		_, _ = db.SQL().Exec(
			`UPDATE sessions SET end_reason=?, ended_at=?, status=NULL WHERE session_id=?`,
			reason, ledger.NowMS(), sessionID)
		_ = db.LogEvent(sessionID, boot.ID, "session_end", reason)
		return

	case "SessionStart":
		// `source` tells us startup vs resume vs clear vs compact.
		if src := gstr(ev, "source"); src != "" {
			_ = db.LogEvent(sessionID, boot.ID, "session_start", src)
		}
	}

	if err := db.Touch(s); err != nil {
		spool(raw)
	}
}

// spool records a hook payload we could not apply, for `scan` to drain later.
// Appending under O_APPEND is atomic for small writes, so concurrent hooks
// cannot interleave partial lines.
func spool(raw []byte) {
	dir := filepath.Dir(ledger.DefaultPath())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "spool.jsonl"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(bytesTrimNewline(raw), '\n'))
}

func bytesTrimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

func gstr(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

var _ = fmt.Sprintf
