package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

func listJSON(t *testing.T, db *ledger.DB, args ...string) []map[string]any {
	t.Helper()
	var out, errw bytes.Buffer
	if rc := runList(db, append([]string{"--json"}, args...), &out, &errw); rc != 0 {
		t.Fatalf("list %v: rc=%d %s", args, rc, errw.String())
	}
	var arr []map[string]any
	if err := json.Unmarshal(out.Bytes(), &arr); err != nil {
		t.Fatalf("list %v: bad json: %v\n%s", args, err, out.String())
	}
	return arr
}

func ids(arr []map[string]any) string {
	var out []string
	for _, o := range arr {
		out = append(out, o["session_id"].(string)[:4])
	}
	return strings.Join(out, ",")
}

// The JSON shape is a contract with scripts: every ledger field, snake_case,
// plus the three computed ones. A field added to ledger.Session without a
// JSON twin fails here rather than silently missing from the output.
func TestListJSONShape(t *testing.T) {
	db := openTestDB(t)
	arr := listJSON(t, db, "--all")
	if len(arr) != 5 {
		t.Fatalf("got %d sessions", len(arr))
	}
	var keys []string
	for k := range arr[0] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := reflect.TypeOf(ledger.Session{}).NumField() + 3
	if len(keys) != want {
		t.Errorf("%d keys, want %d (every Session field + 3): %v", len(keys), want, keys)
	}
	for _, k := range keys {
		if k != strings.ToLower(k) || strings.Contains(k, "-") {
			t.Errorf("key %q is not snake_case", k)
		}
	}

	var b map[string]any
	for _, o := range arr {
		if o["session_id"] == "bbbb2222" {
			b = o
		}
	}
	for k, v := range map[string]any{
		"display_title": "Beta work",
		"resume_cmd":    "cd '/repo/b' && claude --resume bbbb2222",
		"pr_state":      "MERGED",
		"pr_review":     "APPROVED",
		"pr_url":        "https://github.com/o/b/pull/1",
		"archived":      false,
		"state":         "ended",
	} {
		if b[k] != v {
			t.Errorf("%s = %v, want %v", k, b[k], v)
		}
	}
	if age, _ := b["age_seconds"].(float64); age < 7000 || age > 7400 {
		t.Errorf("age_seconds = %v, want ~2h", b["age_seconds"])
	}
	if _, ok := b["prompt_hit"]; ok {
		t.Error("prompt_hit present without a text query")
	}
}

func TestListQuery(t *testing.T) {
	db := openTestDB(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "aaaa,bbbb,cccc"}, // done and archived hidden
		{[]string{"--all"}, "aaaa,bbbb,cccc,dddd,eeee"},
		{[]string{"pr:merged"}, "bbbb"},
		{[]string{"crashed"}, "aaaa"},    // bare state: the pre-query form
		{[]string{"state:done"}, "dddd"}, // asked for, so shown
		{[]string{"is:archived"}, "eeee"},
		{[]string{"feature:rate", "-charlie"}, "aaaa"}, // tokens across args
		{[]string{"--limit", "1"}, "aaaa"},
		{[]string{"--limit=2", "--all"}, "aaaa,bbbb"},
	} {
		if got := ids(listJSON(t, db, tc.args...)); got != tc.want {
			t.Errorf("list %v: got %q, want %q", tc.args, got, tc.want)
		}
	}

	var out, errw bytes.Buffer
	for _, bad := range [][]string{{"--limit", "x"}, {"--limit"}, {"--bogus"}} {
		if rc := runList(db, bad, &out, &errw); rc != 2 {
			t.Errorf("list %v: rc=%d, want 2", bad, rc)
		}
	}
}

func TestSearchCommand(t *testing.T) {
	db := openTestDB(t)
	hist := filepath.Join(t.TempDir(), "history.jsonl")
	var lines string
	for i, p := range []struct{ sid, text string }{
		{"cccc3333", "why is the zebra crossing flaky"},
		{"eeee5555", "zebra stripes in the archived one"},
		{"aaaa1111", "nothing relevant"},
	} {
		lines += fmt.Sprintf(`{"display":%q,"pastedContents":{},"timestamp":%d,"project":"/p","sessionId":%q}`+"\n",
			p.text, time.Now().UnixMilli()+int64(i), p.sid)
	}
	if err := os.WriteFile(hist, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := db.IndexPrompts(hist); err != nil {
		t.Fatal(err)
	}

	var out, errw bytes.Buffer
	if rc := runSearch(db, []string{"zebra", "--json"}, &out, &errw); rc != 0 {
		t.Fatal(errw.String())
	}
	var arr []map[string]any
	if err := json.Unmarshal(out.Bytes(), &arr); err != nil {
		t.Fatal(err)
	}
	// Newest prompt first; archived sessions included — search is history.
	if got := ids(arr); got != "eeee,cccc" {
		t.Errorf("got %q", got)
	}
	if hit, _ := arr[1]["prompt_hit"].(map[string]any); hit == nil || !strings.Contains(hit["snippet"].(string), "zebra") {
		t.Errorf("prompt_hit missing: %v", arr[1]["prompt_hit"])
	}

	out.Reset()
	runSearch(db, []string{"zebra", "crossing"}, &out, &errw)
	if s := out.String(); !strings.Contains(s, "Charlie") || !strings.Contains(s, "/repo/c") ||
		!strings.Contains(s, "» ") {
		t.Errorf("text output missing title, cwd or snippet:\n%s", s)
	}
	if rc := runSearch(db, nil, &out, &errw); rc != 2 {
		t.Error("empty search should be a usage error")
	}
}

// ---------------------------------------------------------------------------
// Prefix resolution and curation.
// ---------------------------------------------------------------------------

func addSession(t *testing.T, db *ledger.DB, id string) {
	t.Helper()
	if err := db.Touch(ledger.Session{SessionID: id, Cwd: "/x", State: "ended", Origin: "test"}); err != nil {
		t.Fatal(err)
	}
}

func TestPrefixResolutionErrors(t *testing.T) {
	db := openTestDB(t)
	addSession(t, db, "abab0001")
	addSession(t, db, "abab0002")

	for _, tc := range []struct {
		name string
		run  func(out, errw *bytes.Buffer) int
		want string
	}{
		{"show ambiguous", func(o, e *bytes.Buffer) int { return runShow(db, []string{"abab"}, o, e) }, "ambiguous"},
		{"show unknown", func(o, e *bytes.Buffer) int { return runShow(db, []string{"zzzz"}, o, e) }, "no such session"},
		{"rename ambiguous", func(o, e *bytes.Buffer) int { return runRename(db, []string{"ab", "x"}, o, e) }, "abab0001"},
		{"note unknown", func(o, e *bytes.Buffer) int { return runNote(db, []string{"zz", "x"}, nil, o, e) }, "no such session"},
		{"archive wildcard", func(o, e *bytes.Buffer) int { return runFlag(db, "archive", []string{"a%"}, o, e) }, "no such session"},
	} {
		var out, errw bytes.Buffer
		if rc := tc.run(&out, &errw); rc != 1 {
			t.Errorf("%s: rc=%d, want 1", tc.name, rc)
		}
		if !strings.Contains(errw.String(), tc.want) {
			t.Errorf("%s: error %q does not mention %q", tc.name, errw.String(), tc.want)
		}
	}
}

// One bad id among several must leave every session untouched.
func TestFlagIsAllOrNothing(t *testing.T) {
	db := openTestDB(t)
	var out, errw bytes.Buffer
	if rc := runFlag(db, "archive", []string{"aaaa", "zzzz", "cccc"}, &out, &errw); rc != 1 {
		t.Fatalf("rc=%d", rc)
	}
	if !strings.Contains(errw.String(), "nothing changed") {
		t.Errorf("stderr: %q", errw.String())
	}
	for _, id := range []string{"aaaa1111", "cccc3333"} {
		if mustGet(t, db, id).Archived {
			t.Errorf("%s archived despite the failed batch", id)
		}
	}

	out.Reset()
	if rc := runFlag(db, "archive", []string{"aaaa", "cccc"}, &out, &errw); rc != 0 {
		t.Fatal(errw.String())
	}
	if out.String() != "archived 2 sessions\n" {
		t.Errorf("stdout %q", out.String())
	}
	runFlag(db, "unarchive", []string{"aaaa"}, &out, &errw)
	runFlag(db, "done", []string{"cccc"}, &out, &errw)
	if mustGet(t, db, "aaaa1111").Archived || mustGet(t, db, "cccc3333").DoneAt == 0 {
		t.Error("unarchive/done did not apply")
	}
	runFlag(db, "undone", []string{"cccc"}, &out, &errw)
	if mustGet(t, db, "cccc3333").DoneAt != 0 {
		t.Error("undone did not apply")
	}
}

func TestRenameAndNote(t *testing.T) {
	db := openTestDB(t)
	var out, errw bytes.Buffer
	if rc := runRename(db, []string{"bbbb", "Shipped", "rate", "card"}, &out, &errw); rc != 0 {
		t.Fatal(errw.String())
	}
	if got := mustGet(t, db, "bbbb2222").UserTitle; got != "Shipped rate card" {
		t.Errorf("title %q", got)
	}
	runRename(db, []string{"bbbb", ""}, &out, &errw)
	if got := mustGet(t, db, "bbbb2222").DisplayTitle(); got != "Beta work" {
		t.Errorf("empty rename should restore the AI title, got %q", got)
	}

	if rc := runNote(db, []string{"aaaa", "-"}, strings.NewReader("line one\nline two\n"), &out, &errw); rc != 0 {
		t.Fatal(errw.String())
	}
	if got := mustGet(t, db, "aaaa1111").Notes; got != "line one\nline two" {
		t.Errorf("note from stdin = %q", got)
	}
	runNote(db, []string{"aaaa"}, nil, &out, &errw)
	if got := mustGet(t, db, "aaaa1111").Notes; got != "" {
		t.Errorf("note not cleared: %q", got)
	}
}

func TestShow(t *testing.T) {
	db := openTestDB(t)
	var out, errw bytes.Buffer
	if rc := runShow(db, []string{"cccc", "--json"}, &out, &errw); rc != 0 {
		t.Fatal(errw.String())
	}
	var o map[string]any
	if err := json.Unmarshal(out.Bytes(), &o); err != nil {
		t.Fatal(err)
	}
	if o["session_id"] != "cccc3333" || o["pr_draft"] != true || o["task"] != "T-042" {
		t.Errorf("show json: %v", o)
	}

	out.Reset()
	runShow(db, []string{"cccc"}, &out, &errw)
	for _, want := range []string{"Charlie", "cccc3333", "rate-card", "T-042", "draft", "claude --resume cccc3333"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("show missing %q:\n%s", want, out.String())
		}
	}
}

// `list` filters across the whole ledger, so its rows cannot be numbered the
// way `restore` numbers its own 40: the footer would send the user to the
// wrong session. It shows ids, which restore resolves globally.
func TestListTextShowsIDs(t *testing.T) {
	db := openTestDB(t)
	var out, errw bytes.Buffer
	if rc := runList(db, []string{"pr:merged"}, &out, &errw); rc != 0 {
		t.Fatalf("rc=%d %s", rc, errw.String())
	}
	got := out.String()
	if !strings.Contains(got, "bbbb2222") {
		t.Errorf("row has no session id:\n%s", got)
	}
	if !strings.Contains(got, "claude-lord restore <id>") || strings.Contains(got, "restore <n>") {
		t.Errorf("footer must point at restore <id>:\n%s", got)
	}
	if strings.Contains(got, "--last-crash --print") {
		t.Errorf("list footer offers the crash script:\n%s", got)
	}
}

// A short id is eight hex characters, and some are all digits. Such an id must
// resolve as an id, not be read as an out-of-range row number of restore's
// own listing; a small number still indexes that listing.
func TestRestoreTargetNumericID(t *testing.T) {
	db := openTestDB(t)
	addSession(t, db, "12345678-aaaa")
	list, err := db.List("", 40)
	if err != nil {
		t.Fatal(err)
	}
	s, err := restoreTarget(db, list, "12345678")
	if err != nil || s.SessionID != "12345678-aaaa" {
		t.Errorf("numeric id: got %q, %v", s.SessionID, err)
	}
	s, err = restoreTarget(db, list, "1")
	if err != nil || s.SessionID != list[0].SessionID {
		t.Errorf("row number: got %q, %v", s.SessionID, err)
	}
	if _, err := restoreTarget(db, list, "99"); err == nil {
		t.Error("out-of-range row number resolved")
	}
	// Outside the 40-row listing, an id still restores.
	s, err = restoreTarget(db, list, "eeee")
	if err != nil || s.SessionID != "eeee5555" {
		t.Errorf("archived id: got %q, %v", s.SessionID, err)
	}
}

// show and list --json hand out a resume command; for a session whose
// worktree is gone it must be the one restore would run, from the stand-in
// directory, not a cd into a path that no longer exists.
func TestResumeCmdUsesStandInDir(t *testing.T) {
	t.Setenv("CLAUDE_LORD_WORKSPACES", "")
	db := openTestDB(t)
	main := t.TempDir()
	gone := filepath.Join(main, ".claude", "worktrees", "gone")
	if err := db.Touch(ledger.Session{SessionID: "ffff6666", Cwd: gone, RepoRoot: main,
		WorktreeRoot: gone, IsWorktree: true, Branch: "feat", State: "ended", Origin: "test"}); err != nil {
		t.Fatal(err)
	}
	want := "cd " + shellQuote(main) + " && claude --resume ffff6666"

	var out, errw bytes.Buffer
	if rc := runShow(db, []string{"ffff", "--json"}, &out, &errw); rc != 0 {
		t.Fatal(errw.String())
	}
	var o map[string]any
	if err := json.Unmarshal(out.Bytes(), &o); err != nil {
		t.Fatal(err)
	}
	if o["resume_cmd"] != want {
		t.Errorf("show --json resume_cmd = %q, want %q", o["resume_cmd"], want)
	}
	for _, j := range listJSON(t, db, "id:ffff") {
		if j["resume_cmd"] != want {
			t.Errorf("list --json resume_cmd = %q, want %q", j["resume_cmd"], want)
		}
	}
	out.Reset()
	runShow(db, []string{"ffff"}, &out, &errw)
	if !strings.Contains(out.String(), want) {
		t.Errorf("show text lacks %q:\n%s", want, out.String())
	}
}
