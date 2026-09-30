package claudefs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// LiveSession is one entry from ~/.claude/sessions/<PID>.json.
type LiveSession struct {
	PID       int
	SessionID string
	Cwd       string
	Name      string // auto-derived, e.g. "claude-lord-78"
	Status    string // "idle" | "busy"
	StartedAt int64  // unix ms
	ProcStart string // /proc/<pid>/stat field 22, as text
	Version   string
	Kind      string
}

// LiveSessions returns registry entries whose process is genuinely still
// running. Verifying the PID alone is not enough: PID reuse would silently
// resurrect a dead session, so the recorded ProcStart must also match.
func LiveSessions() ([]LiveSession, error) {
	entries, err := filepath.Glob(filepath.Join(RegistryDir(), "*.json"))
	if err != nil {
		return nil, err
	}

	out := make([]LiveSession, 0, len(entries))
	for _, path := range entries {
		s, ok := parseRegistryFile(path)
		if !ok {
			continue // unreadable or unexpected shape — skip, never fail
		}
		if alive, _ := ProcessAlive(s.PID, s.ProcStart); alive {
			out = append(out, s)
		}
	}
	return out, nil
}

func parseRegistryFile(path string) (LiveSession, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return LiveSession{}, false
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return LiveSession{}, false
	}

	s := LiveSession{
		SessionID: str(m, "sessionId"),
		Cwd:       str(m, "cwd"),
		Name:      str(m, "name"),
		Status:    str(m, "status"),
		ProcStart: str(m, "procStart"),
		Version:   str(m, "version"),
		Kind:      str(m, "kind"),
		PID:       int(num(m, "pid")),
		StartedAt: int64(num(m, "startedAt")),
	}
	if s.SessionID == "" || s.PID <= 0 {
		return LiveSession{}, false
	}
	return s, true
}

// ProcessAlive reports whether pid is running AND is the same process that the
// registry recorded, by comparing /proc/<pid>/stat field 22 (starttime, in
// clock ticks since boot) against wantProcStart.
//
// The value is only comparable within a single boot — it is ticks-since-boot,
// not an absolute timestamp.
//
// An empty wantProcStart falls back to a bare existence check.
//
// Linux-only: depends on procfs.
func ProcessAlive(pid int, wantProcStart string) (bool, error) {
	raw, err := readProcStat(pid)
	if err != nil {
		return false, nil // not running
	}
	if wantProcStart == "" {
		return true, nil
	}
	got, err := starttimeField(string(raw))
	if err != nil {
		return false, err
	}
	return got == wantProcStart, nil
}

// readProcStat is the one procfs read liveness depends on. A variable so tests
// can model dead, live and PID-reused processes without spawning any.
var readProcStat = func(pid int) ([]byte, error) {
	return os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
}

// starttimeField extracts field 22 from a /proc/<pid>/stat line.
//
// Field 2 (comm) is wrapped in parentheses and may itself contain spaces and
// parentheses, so naive whitespace splitting is wrong. Everything after the
// LAST ')' is fields 3..N.
func starttimeField(stat string) (string, error) {
	i := strings.LastIndex(stat, ")")
	if i < 0 || i+2 > len(stat) {
		return "", fmt.Errorf("malformed /proc stat line")
	}
	fields := strings.Fields(stat[i+1:])
	const idx = 22 - 3 // fields[0] is field 3 (state)
	if len(fields) <= idx {
		return "", fmt.Errorf("stat has %d fields after comm, need %d", len(fields), idx+1)
	}
	return fields[idx], nil
}

func str(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

func num(m map[string]any, k string) float64 {
	switch v := m[k].(type) {
	case float64:
		return v
	case string:
		f, _ := strconv.ParseFloat(v, 64)
		return f
	}
	return 0
}
