package claudefs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"syscall"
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

// Prompt is one human prompt recorded in history.jsonl.
type Prompt struct {
	SessionID string
	TS        int64 // unix ms
	Text      string
}

// FileIdentity is the (inode, size) pair an incremental reader needs to decide
// whether its byte offset is still meaningful. history.jsonl is append-only, so
// a smaller size or a different inode means the file was rotated, truncated or
// replaced — and the saved offset now points into unrelated bytes.
type FileIdentity struct {
	Inode uint64
	Size  int64
}

// StatIdentity returns the identity of path.
func StatIdentity(path string) (FileIdentity, error) {
	st, err := os.Stat(path)
	if err != nil {
		return FileIdentity{}, err
	}
	id := FileIdentity{Size: st.Size()}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		id.Inode = sys.Ino
	}
	return id, nil
}

// ReadPromptsFrom returns every prompt recorded after byte offset `from`, and
// the offset just past the last COMPLETE line consumed.
//
// A final line without a trailing newline is a writer mid-append: it is left
// unconsumed (the returned offset stops before it) so the next call reads it
// whole, instead of either losing it or indexing half a prompt. Malformed but
// complete lines are consumed and skipped — they will never become valid, and
// refusing to move past them would wedge ingestion forever.
//
// bufio.Reader rather than Scanner: a pasted prompt can be megabytes, and a
// Scanner's line cap would turn one large paste into a permanent stall.
func ReadPromptsFrom(path string, from int64) ([]Prompt, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, from, err
	}

	var out []Prompt
	off := from
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, off, nil // partial tail (if any) deliberately unconsumed
			}
			return out, off, err
		}
		off += int64(len(line))
		if p, ok := parsePromptLine(bytes.TrimSpace(line)); ok {
			out = append(out, p)
		}
	}
}

// parsePromptLine decodes one history record. Records lacking a session or any
// text carry nothing searchable and are dropped.
func parsePromptLine(b []byte) (Prompt, bool) {
	if len(b) == 0 {
		return Prompt{}, false
	}
	var rec map[string]any
	if json.Unmarshal(b, &rec) != nil {
		return Prompt{}, false
	}
	p := Prompt{
		SessionID: str(rec, "sessionId"),
		TS:        int64(num(rec, "timestamp")),
		Text:      str(rec, "display"),
	}
	if p.SessionID == "" || p.Text == "" {
		return Prompt{}, false
	}
	return p, true
}
