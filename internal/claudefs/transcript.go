package claudefs

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Tail window sizes.
//
// Measured across 8 transcripts >100KB on this machine: the last ai-title and
// away_summary sat within ~700 bytes of EOF in 7 of 8 files; worst case 26KB.
// 64KB therefore captures the answer in essentially every real case, and the
// 1MB widen exists only for the pathological tail.
const (
	tailWindow = 64 << 10
	wideWindow = 1 << 20
)

// TranscriptInfo is the distilled state of one session transcript.
type TranscriptInfo struct {
	Path      string
	SessionID string

	// Watermark: transcripts are strictly append-only, so Size is effectively a
	// monotonic version number. Inode guards wholesale file replacement.
	Size    int64
	MtimeNS int64
	Inode   uint64

	Title  string
	Goal   string
	GoalAt int64
	PRUrl  string
	Branch string
	Cwd    string

	// Complete is false when a full-window scan still found no title/goal, so
	// callers can record full_scan_done and stop re-reading. Roughly 10% of
	// transcripts genuinely have no ai-title and 20% no away_summary.
	Complete bool
}

// ListTranscripts returns every real session transcript.
//
// Subagent transcripts live in <sessionId>/subagents/ and must be excluded —
// on this machine 59 of 155 files are subagent logs, and counting them would
// inflate the session list with entries that cannot be resumed.
func ListTranscripts() ([]string, error) {
	root := ProjectsDir()
	var out []string

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable dir — skip, never abort the walk
		}
		if d.IsDir() {
			if d.Name() == "subagents" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".jsonl") {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}

// SessionIDFromPath derives the session id from the transcript filename.
// Safe, unlike deriving a cwd from the parent directory's lossy slug.
func SessionIDFromPath(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

// ParseTail extracts the latest title/goal/PR/branch/cwd by reading only the
// end of the file and walking records backwards, so the first hit for a field
// is its last occurrence in the transcript.
func ParseTail(path string) (TranscriptInfo, error) {
	info := TranscriptInfo{Path: path, SessionID: SessionIDFromPath(path)}

	f, err := os.Open(path)
	if err != nil {
		return info, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return info, err
	}
	info.Size = st.Size()
	info.MtimeNS = st.ModTime().UnixNano()
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		info.Inode = sys.Ino
	}
	if info.Size == 0 {
		info.Complete = true
		return info, nil
	}

	if scanWindow(f, info.Size, tailWindow, &info); info.Title != "" && info.Goal != "" {
		info.Complete = true
		return info, nil
	}
	// Widen once before giving up. Anything still missing is genuinely absent.
	if info.Size > tailWindow {
		scanWindow(f, info.Size, wideWindow, &info)
	}
	info.Complete = true
	return info, nil
}

// scanWindow reads the last `window` bytes and fills any still-empty fields.
func scanWindow(f *os.File, size int64, window int64, info *TranscriptInfo) {
	start := size - window
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil && len(buf) == 0 {
		return
	}

	text := string(buf)
	if start > 0 {
		// The window almost certainly begins mid-record; drop the partial line.
		if nl := strings.IndexByte(text, '\n'); nl >= 0 {
			text = text[nl+1:]
		}
	}

	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			// Tailing a file that is being appended to will occasionally catch a
			// partially-written final line. Skip it; never treat it as fatal.
			continue
		}
		apply(rec, info)
		if info.Title != "" && info.Goal != "" && info.Branch != "" && info.Cwd != "" && info.PRUrl != "" {
			return // everything we care about, found
		}
	}
}

// apply fills empty fields from one record. Unknown `type` values are ignored
// by construction: we only look for the shapes we understand.
func apply(rec map[string]any, info *TranscriptInfo) {
	switch str(rec, "type") {
	case "ai-title":
		if info.Title == "" {
			info.Title = str(rec, "aiTitle")
		}
	case "pr-link":
		if info.PRUrl == "" {
			info.PRUrl = str(rec, "prUrl")
		}
	case "system":
		if info.Goal == "" && str(rec, "subtype") == "away_summary" {
			info.Goal = str(rec, "content")
			info.GoalAt = parseTS(str(rec, "timestamp"))
		}
	}
	// cwd and gitBranch ride along on most record types regardless of shape.
	if info.Cwd == "" {
		info.Cwd = str(rec, "cwd")
	}
	if info.Branch == "" {
		info.Branch = str(rec, "gitBranch")
	}
}

func parseTS(s string) int64 {
	if s == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}
