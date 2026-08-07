package claudefs

import (
	"bufio"
	"encoding/json"
	"os"
)

// HistoryEntry is the newest activity recorded for one session in
// ~/.claude/history.jsonl.
type HistoryEntry struct {
	SessionID string
	Project   string // the cwd the session ran in — authoritative, unlike the slug
	LastMS    int64
	Prompts   int
}

// ReadHistory collapses history.jsonl to one entry per session.
//
// history.jsonl is append-only and survives reboots, which makes it the only
// durable record of sessions that predate this tool. It is the backstop for
// backfill, and the safety net if the ledger is ever lost.
//
// A truncated or malformed final line is expected (the file may be mid-append)
// and is skipped rather than treated as an error.
func ReadHistory() (map[string]*HistoryEntry, error) {
	f, err := os.Open(HistoryPath())
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make(map[string]*HistoryEntry)
	sc := bufio.NewScanner(f)
	// Prompts can be long; give the scanner room before it errors out.
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)

	for sc.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			continue
		}
		id := str(rec, "sessionId")
		project := str(rec, "project")
		if id == "" || project == "" {
			continue
		}
		ts := int64(num(rec, "timestamp"))

		e, ok := out[id]
		if !ok {
			out[id] = &HistoryEntry{SessionID: id, Project: project, LastMS: ts, Prompts: 1}
			continue
		}
		e.Prompts++
		if ts >= e.LastMS {
			e.LastMS = ts
			e.Project = project // cwd can change mid-session; keep the newest
		}
	}
	// A scanner error (e.g. an over-long line) still leaves everything parsed so
	// far usable, so surface the data and let the caller decide.
	return out, sc.Err()
}
