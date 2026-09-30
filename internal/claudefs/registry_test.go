package claudefs

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// fakeStat renders a /proc/<pid>/stat line whose field 22 is starttime. comm
// deliberately contains ") (" to keep starttimeField honest.
func fakeStat(pid int, starttime string) []byte {
	fields := make([]string, 20) // fields 3..22
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = "S"
	fields[19] = starttime
	return []byte(fmt.Sprintf("%d (claude) (x) %s\n", pid, strings.Join(fields, " ")))
}

// Only entries whose pid is running AND whose procStart matches count as live;
// everything else is what lets the scan demote a row.
func TestLiveSessionsValidatesPIDAndProcStart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_DIR", dir)
	reg := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(reg, 0o755); err != nil {
		t.Fatal(err)
	}
	entries := []struct {
		pid       int
		id, start string
	}{
		{100, "alive", "5000"},
		{200, "reused", "6000"}, // pid now belongs to a different process
		{300, "dead", "7000"},   // registry file left behind, process gone
		{400, "nostart", ""},    // old registry format: existence check only
	}
	for _, e := range entries {
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":"/w","procStart":%q}`, e.pid, e.id, e.start)
		if err := os.WriteFile(filepath.Join(reg, fmt.Sprintf("%d.json", e.pid)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(reg, "junk.json"), []byte("{"), 0o644)

	procs := map[int][]byte{100: fakeStat(100, "5000"), 200: fakeStat(200, "9999"), 400: fakeStat(400, "1")}
	orig := readProcStat
	readProcStat = func(pid int) ([]byte, error) {
		if b, ok := procs[pid]; ok {
			return b, nil
		}
		return nil, os.ErrNotExist
	}
	t.Cleanup(func() { readProcStat = orig })

	live, err := LiveSessions()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range live {
		got = append(got, l.SessionID)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "alive,nostart" {
		t.Errorf("live = %v, want [alive nostart]", got)
	}
}
