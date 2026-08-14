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
// Sampling transcripts >100KB, the last ai-title and away_summary sit within
// ~1KB of EOF in the overwhelming majority of files. 64KB therefore captures
// the answer in essentially every real case, and the 1MB widen exists only for
// the pathological tail.
const (
	tailWindow = 64 << 10
	wideWindow = 1 << 20
)

// ParserVersion identifies what ParseTail knows how to extract. Bump it in the
// same commit as any change that would produce a different TranscriptInfo for
// an unchanged file — a new field, a fixed classifier, a widened window.
//
// Callers cache results keyed on the file watermark, which only answers "has
// the file changed". Without this, teaching the parser something new leaves
// every cached transcript stale forever, because finished sessions never grow
// again and so never invalidate their own watermark. Bumping the version is
// what forces those rows to be re-read exactly once.
const ParserVersion = 1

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

	// LastMsg is the most recent thing the human actually typed. It answers
	// "what was I doing here?" for the ~20% of sessions that never produced an
	// away_summary, and is fresher than the goal for the ones that did.
	LastMsg   string
	LastMsgAt int64

	// Complete is false when a full-window scan still found no title/goal, so
	// callers can record full_scan_done and stop re-reading. Roughly 10% of
	// transcripts genuinely have no ai-title and 20% no away_summary.
	Complete bool
}

// ListTranscripts returns every real session transcript.
//
// Subagent transcripts live in <sessionId>/subagents/ and must be excluded.
// They can easily outnumber real sessions, and counting them would inflate the
// list with entries that cannot be resumed.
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

	if scanWindow(f, info.Size, tailWindow, &info); info.Title != "" && info.Goal != "" && info.LastMsg != "" {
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
		if info.Title != "" && info.Goal != "" && info.Branch != "" && info.Cwd != "" &&
			info.PRUrl != "" && info.LastMsg != "" {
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
	case "user":
		if info.LastMsg == "" {
			if text, ok := humanPrompt(rec); ok {
				info.LastMsg = text
				info.LastMsgAt = parseTS(str(rec, "timestamp"))
			}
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

// humanPrompt reports whether a `type:"user"` record is something the human
// actually typed, and returns its text.
//
// Most user records are NOT prompts. Tool results, injected skill bodies,
// slash-command expansions, bash-input echoes, compact continuations and
// task notifications all arrive wearing the same type. Three filters, in
// descending order of reliability:
//
//  1. origin.kind — present in current transcripts, and decisive: "human" vs
//     "task-notification". Nothing typed by a person is ever anything else.
//  2. isMeta / isSidechain — injected context and subagent turns.
//  3. shape of the text — the only signal older transcripts (no origin field)
//     offer. Every synthetic form there is wrapped in a tag, so a leading '<'
//     is a reliable reject.
func humanPrompt(rec map[string]any) (string, bool) {
	if b, ok := rec["isMeta"].(bool); ok && b {
		return "", false
	}
	if b, ok := rec["isSidechain"].(bool); ok && b {
		return "", false
	}
	o, hasOrigin := rec["origin"].(map[string]any)
	if hasOrigin && str(o, "kind") != "human" {
		return "", false
	}

	// Typed prompts carry their text as a plain string. A block list means the
	// harness assembled the record — an interrupt marker, a tool result, an
	// injected skill body — so require an explicit human origin before
	// believing one. Older transcripts have no origin field at all, and every
	// block-list record in them is synthetic.
	text, wasList := promptText(rec)
	if wasList && !hasOrigin {
		return "", false
	}
	if text == "" || strings.HasPrefix(text, "<") {
		return "", false
	}
	// Bracketed status lines ("[Request interrupted by user]") are written by
	// the harness in the user's voice; nothing was typed.
	if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
		return "", false
	}
	// A /compact hand-off is the model's summary of the session, not a prompt.
	if strings.HasPrefix(text, "This session is being continued") {
		return "", false
	}
	return text, true
}

// promptText pulls the text out of message.content, which is either a plain
// string or a block list, and reports which shape it found so the caller can
// hold the two to different standards.
//
// Non-text blocks — tool_result, image — disqualify nothing on their own; they
// simply contribute no text, so a pure tool-result record comes back empty.
func promptText(rec map[string]any) (text string, wasList bool) {
	msg, ok := rec["message"].(map[string]any)
	if !ok {
		return "", false
	}
	switch c := msg["content"].(type) {
	case string:
		return clean(c), false
	case []any:
		var parts []string
		for _, b := range c {
			blk, ok := b.(map[string]any)
			if !ok || str(blk, "type") != "text" {
				continue
			}
			if t := clean(str(blk, "text")); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, " "), true
	}
	return "", false
}

// clean flattens a prompt to a single display line: system-reminders the
// harness appends are dropped, then all whitespace collapses to single spaces.
func clean(s string) string {
	for {
		open := strings.Index(s, "<system-reminder>")
		if open < 0 {
			break
		}
		end := strings.Index(s[open:], "</system-reminder>")
		if end < 0 {
			s = s[:open] // unterminated — everything after it is reminder
			break
		}
		s = s[:open] + s[open+end+len("</system-reminder>"):]
	}
	return strings.Join(strings.Fields(s), " ")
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
