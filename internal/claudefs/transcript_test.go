package claudefs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// rec decodes a JSON literal into the permissive map shape the parser works on,
// so the tests describe real transcript records rather than Go structs.
func rec(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("bad test record: %v", err)
	}
	return m
}

// Most `type:"user"` records are not prompts. Getting this wrong shows a tool
// result or an injected skill body on the row where the user's own words belong.
func TestHumanPrompt(t *testing.T) {
	cases := []struct {
		name string
		json string
		want string // "" means: not a human prompt
	}{{
		name: "typed prompt",
		json: `{"type":"user","origin":{"kind":"human"},
		        "message":{"content":"fix the flaky test"}}`,
		want: "fix the flaky test",
	}, {
		name: "task notification",
		json: `{"type":"user","origin":{"kind":"task-notification"},
		        "message":{"content":"agent finished"}}`,
	}, {
		name: "tool result",
		json: `{"type":"user","message":{"content":[
		        {"type":"tool_result","tool_use_id":"x","content":"PASS"}]}}`,
	}, {
		name: "injected skill body",
		json: `{"type":"user","isMeta":true,"origin":{"kind":"human"},
		        "message":{"content":[{"type":"text","text":"Base directory for this skill"}]}}`,
	}, {
		name: "subagent turn",
		json: `{"type":"user","isSidechain":true,"origin":{"kind":"human"},
		        "message":{"content":"summarise this file"}}`,
	}, {
		// The harness writes these in the user's voice; nothing was typed.
		name: "interrupt marker",
		json: `{"type":"user","message":{"content":[
		        {"type":"text","text":"[Request interrupted by user]"}]}}`,
	}, {
		// Legacy transcripts carry no origin field, so shape is the only signal.
		name: "legacy slash command",
		json: `{"type":"user","message":{"content":"<command-name>/model</command-name>"}}`,
	}, {
		name: "legacy bash echo",
		json: `{"type":"user","message":{"content":"<bash-input> ls -la"}}`,
	}, {
		name: "legacy typed prompt",
		json: `{"type":"user","message":{"content":"say ok"}}`,
		want: "say ok",
	}, {
		name: "compact hand-off",
		json: `{"type":"user","message":{"content":"This session is being continued from a previous..."}}`,
	}, {
		// A prompt with pasted content is a block list, but a genuine one always
		// carries the human origin that synthetic block records lack.
		name: "block list with human origin",
		json: `{"type":"user","origin":{"kind":"human"},
		        "message":{"content":[{"type":"text","text":"look at this"}]}}`,
		want: "look at this",
	}, {
		name: "system reminder stripped",
		json: `{"type":"user","origin":{"kind":"human"},
		        "message":{"content":"ship it<system-reminder>\nbe careful\n</system-reminder>"}}`,
		want: "ship it",
	}, {
		name: "collapsed to one line",
		json: `{"type":"user","origin":{"kind":"human"},
		        "message":{"content":"first line\n\n  second\tline  "}}`,
		want: "first line second line",
	}}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := humanPrompt(rec(t, tc.json))
			if tc.want == "" {
				if ok {
					t.Fatalf("accepted a non-prompt record: %q", got)
				}
				return
			}
			if !ok {
				t.Fatalf("rejected a real prompt")
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The parser walks records backwards, so the first prompt it meets must be the
// last one the user sent — not the first, and not an intervening tool result.
func TestParseTailTakesLastPrompt(t *testing.T) {
	lines := []string{
		`{"type":"user","origin":{"kind":"human"},"cwd":"/repo","gitBranch":"main","message":{"content":"first thing"}}`,
		`{"type":"assistant","message":{"content":"ok"}}`,
		`{"type":"user","origin":{"kind":"human"},"timestamp":"2026-08-13T09:54:29.156Z","message":{"content":"second thing"}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","content":"PASS"}]}}`,
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	var body string
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	info, err := ParseTail(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.LastMsg != "second thing" {
		t.Errorf("LastMsg = %q, want %q", info.LastMsg, "second thing")
	}
	if info.LastMsgAt == 0 {
		t.Error("LastMsgAt not set from the record timestamp")
	}
	if info.Cwd != "/repo" || info.Branch != "main" {
		t.Errorf("cwd/branch lost: %q %q", info.Cwd, info.Branch)
	}
}

// A partially-written final line is normal when tailing a live session and must
// never cost us the records below it.
func TestParseTailToleratesTruncatedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	body := `{"type":"user","origin":{"kind":"human"},"message":{"content":"real prompt"}}` + "\n" +
		`{"type":"assistant","message":{"content":"half a rec`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := ParseTail(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.LastMsg != "real prompt" {
		t.Errorf("LastMsg = %q", info.LastMsg)
	}
}
