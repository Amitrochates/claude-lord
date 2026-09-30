package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// ---------------------------------------------------------------------------
// Helpers.
// ---------------------------------------------------------------------------

func send(m model, msg tea.Msg) (model, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(model), cmd
}

func keyType(m model, t tea.KeyType) model {
	m, _ = send(m, tea.KeyMsg{Type: t})
	return m
}

func typeText(m model, s string) model {
	for _, r := range s {
		if r == ' ' {
			m = keyType(m, tea.KeySpace)
			continue
		}
		m = press(m, string(r))
	}
	return m
}

// visibleIDs lists session ids in row order, first 4 chars each.
func visibleIDs(m model) string {
	var out []string
	for _, r := range m.rows {
		if !r.isHeader {
			out = append(out, r.sess.SessionID[:4])
		}
	}
	return strings.Join(out, ",")
}

func cursorID(t *testing.T, m model) string {
	t.Helper()
	s, ok := m.current()
	if !ok {
		t.Fatalf("cursor (%d) is not on a session", m.cursor)
	}
	return s.SessionID
}

func moveTo(t *testing.T, m model, id string) model {
	t.Helper()
	for i, r := range m.rows {
		if !r.isHeader && r.sess.SessionID == id {
			m.cursor = i
			return m
		}
	}
	t.Fatalf("session %s not on screen: %s", id, visibleIDs(m))
	return m
}

// richFixture covers every curated and derived field the picker renders.
func richFixture() []ledger.Session {
	h := int64(3600_000)
	now := time.Now().UnixMilli()
	return []ledger.Session{
		{SessionID: "aaaa1111", Cwd: "/repo/a", RepoRoot: "/repo/a", Title: "Alpha work",
			State: "crashed", FirstSeen: now - 50*h, LastSeen: now - 1*h,
			Feature: "rate-card", Task: "T-042"},
		{SessionID: "bbbb2222", Cwd: "/repo/b", RepoRoot: "/repo/b", Title: "Beta work",
			State: "ended", FirstSeen: now - 10*h, LastSeen: now - 2*h,
			PRUrl: "https://github.com/o/b/pull/1", PRState: "MERGED", PRReview: "APPROVED"},
		{SessionID: "cccc3333", Cwd: "/repo/c", RepoRoot: "/repo/c", Title: "Charlie",
			State: "live", FirstSeen: now - 90*h, LastSeen: now - 3*h,
			Feature: "rate-card", Task: "T-042",
			PRUrl: "https://github.com/o/c/pull/2", PRState: "OPEN", PRDraft: true},
		{SessionID: "dddd4444", Cwd: "/repo/a", RepoRoot: "/repo/a", Title: "Delta",
			State: "parked", FirstSeen: now - 5*h, LastSeen: now - 4*h, DoneAt: now},
		{SessionID: "eeee5555", Cwd: "/repo/b", RepoRoot: "/repo/b", Title: "Echo",
			State: "ended", FirstSeen: now - 1*h, LastSeen: now - 5*h, Archived: true},
	}
}

// flatModel is richFixture in flat view, so ordering tests are not also
// testing grouping.
func flatModel() model {
	m := newModel(richFixture(), "")
	m.view = viewFlat
	m.rebuild()
	return m
}

// openTestDB seeds a temporary ledger with richFixture, curated and derived
// fields included, so writes go through the real setters.
func openTestDB(t *testing.T) *ledger.DB {
	t.Helper()
	db, err := ledger.Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, s := range richFixture() {
		s.Origin = "test"
		if err := db.Touch(s); err != nil {
			t.Fatal(err)
		}
		if s.PRUrl != "" {
			if err := db.SetPR(s.SessionID, s.PRState, s.PRReview, s.PRDraft, 1); err != nil {
				t.Fatal(err)
			}
		}
		if s.Feature != "" {
			if err := db.SetFeature(s.SessionID, s.Feature, s.Task); err != nil {
				t.Fatal(err)
			}
		}
		if s.DoneAt > 0 {
			if err := db.SetDone([]string{s.SessionID}, true); err != nil {
				t.Fatal(err)
			}
		}
		if s.Archived {
			if err := db.SetArchived([]string{s.SessionID}, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	return db
}

func dbModel(t *testing.T) (model, *ledger.DB) {
	t.Helper()
	db := openTestDB(t)
	list, err := loadAll(db)
	if err != nil {
		t.Fatal(err)
	}
	m := newModel(list, "")
	m.db = db
	return m, db
}

func mustGet(t *testing.T, db *ledger.DB, id string) ledger.Session {
	t.Helper()
	s, err := db.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// ---------------------------------------------------------------------------
// Filter, sort, view.
// ---------------------------------------------------------------------------

// The default view is the working set: ended sessions stay (they are most of
// the list), done and archived go. Every state must be reachable by tab.
func TestFilterCycle(t *testing.T) {
	m := flatModel()
	for _, tc := range []struct{ filter, want string }{
		{"active", "aaaa,bbbb,cccc"},
		{"crashed", "aaaa"},
		{"live", "cccc"},
		{"parked", ""}, // dddd is parked but done
		{"ended", "bbbb"},
		{"done", "dddd"},
		{"archived", "eeee"},
		{"active", "aaaa,bbbb,cccc"}, // wraps
	} {
		if got := filterName(m.filter); got != tc.filter {
			t.Fatalf("filter = %q, want %q", got, tc.filter)
		}
		if got := visibleIDs(m); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.filter, got, tc.want)
		}
		if !strings.Contains(stripStyle(m.View()), "·  "+tc.filter) {
			t.Errorf("%s: filter name missing from header", tc.filter)
		}
		m = keyType(m, tea.KeyTab)
	}
}

func TestSortCycle(t *testing.T) {
	m := flatModel()
	for _, tc := range []struct{ name, want string }{
		{"last active", "aaaa,bbbb,cccc"},
		{"first seen", "bbbb,aaaa,cccc"},
		{"title", "aaaa,bbbb,cccc"},
		{"state", "aaaa,cccc,bbbb"}, // crashed, live, ended
		{"last active", "aaaa,bbbb,cccc"},
	} {
		if sortNames[m.sort] != tc.name {
			t.Fatalf("sort = %q, want %q", sortNames[m.sort], tc.name)
		}
		if got := visibleIDs(m); got != tc.want {
			t.Errorf("sort %s: got %q, want %q", tc.name, got, tc.want)
		}
		if !strings.Contains(stripStyle(m.View()), "sort: "+tc.name) {
			t.Errorf("sort %s missing from header", tc.name)
		}
		m = press(m, "s")
	}
}

// Title sort has to be about titles, not about which session ran last.
func TestSortTitleOrdersAlphabetically(t *testing.T) {
	s := richFixture()
	s[0].Title = "zulu"
	m := newModel(s, "")
	m.view, m.sort = viewFlat, sortTitle
	m.rebuild()
	if got := visibleIDs(m); got != "bbbb,cccc,aaaa" {
		t.Errorf("got %q", got)
	}
}

func TestViewCycle(t *testing.T) {
	m := newModel(richFixture(), "")
	if viewNames[m.view] != "repo" {
		t.Fatalf("default view = %s", viewNames[m.view])
	}

	m = press(m, "v") // feature
	var headers []string
	for _, r := range m.rows {
		if r.isHeader {
			headers = append(headers, stripStyle(r.label))
		}
	}
	joined := strings.Join(headers, " | ")
	// aaaa and cccc share a feature across two repos; bbbb has none and
	// falls back to its repo.
	if !strings.Contains(joined, "rate-card  [T-042]  (2, 1 live)") {
		t.Errorf("feature header missing or wrong: %s", joined)
	}
	if !strings.Contains(joined, "b  (1)") {
		t.Errorf("featureless session should group by repo: %s", joined)
	}
	if len(headers) != 2 {
		t.Errorf("want 2 groups, got %d: %s", len(headers), joined)
	}
	if !strings.Contains(stripStyle(m.View()), "view: feature") {
		t.Error("view name missing from header")
	}

	m = press(m, "v") // flat
	for _, r := range m.rows {
		if r.isHeader {
			t.Fatal("flat view must have no headers")
		}
	}
	// Without headers the repo has to be on the row.
	if !strings.Contains(stripStyle(m.View()), "a · Alpha work") {
		t.Error("flat rows should name their repo")
	}
	m = press(m, "v")
	if m.view != viewRepo {
		t.Error("view did not wrap to repo")
	}
}

// ---------------------------------------------------------------------------
// Search.
// ---------------------------------------------------------------------------

func TestSearchTokens(t *testing.T) {
	for _, tc := range []struct{ q, want string }{
		{"state:crashed", "aaaa"},
		{"repo:b", "bbbb"},
		{"pr:merged", "bbbb"},
		{"pr:draft", "cccc"},
		{"feature:rate", "aaaa,cccc"},
		{"-alpha", "bbbb,cccc"},
		{`"beta work"`, "bbbb"},
		// Put-away sessions come back when the query asks for them.
		{"state:done", "dddd"},
		{"is:archived", "eeee"},
		{"state:bogus", ""},
	} {
		m := flatModel()
		m = press(m, "/")
		m = typeText(m, tc.q)
		if got := visibleIDs(m); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.q, got, tc.want)
		}
	}
}

// The token syntax is only learnable if it is on screen while typing.
func TestSearchShowsHint(t *testing.T) {
	m := press(newModel(richFixture(), ""), "/")
	if !strings.Contains(stripStyle(m.View()), "state:live") {
		t.Error("search mode shows no token hint")
	}
}

// A session found only through its prompt history carries the matching
// prompt on its row and in the detail pane; one that matches on its own
// fields shows its usual message.
func TestPromptHitSnippet(t *testing.T) {
	m := flatModel()
	m.search = "kanban"
	m.hits = map[string]ledger.PromptHit{
		"bbbb2222": {Count: 3, Snippet: "fix the kanban drag handle"},
	}
	m.hitsFor = "kanban"
	m.rebuild()
	if got := visibleIDs(m); got != "bbbb" {
		t.Fatalf("got %q", got)
	}
	m.width = 160
	view := stripStyle(m.View())
	if !strings.Contains(view, "» fix the kanban drag handle") {
		t.Error("snippet missing from row")
	}
	if !strings.Contains(view, "prompt match (3)") {
		t.Error("snippet missing from detail")
	}

	// Hits for a different text must not apply to this one.
	m.search = "kanba"
	m.rebuild()
	if got := visibleIDs(m); got != "" {
		t.Errorf("stale prompt hits leaked into a newer search: %q", got)
	}
}

// End to end against a real prompt index: typing schedules a debounced
// search, a superseded tick does nothing, and the result merges in.
func TestSearchQueriesPromptIndex(t *testing.T) {
	m, db := dbModel(t)
	hist := filepath.Join(t.TempDir(), "history.jsonl")
	line := fmt.Sprintf(`{"display":%q,"pastedContents":{},"timestamp":%d,"project":"/p","sessionId":%q}`+"\n",
		"please refactor the zebra module", time.Now().UnixMilli(), "cccc3333")
	if err := os.WriteFile(hist, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := db.IndexPrompts(hist); err != nil {
		t.Fatal(err)
	}

	m = press(m, "/")
	m = typeText(m, "zeb")
	if got := visibleIDs(m); got != "" {
		t.Fatalf("before the index answers, nothing matches: %q", got)
	}
	m, cmd := send(m, searchTickMsg{seq: m.searchSeq - 1})
	if cmd != nil {
		t.Fatal("a superseded tick must not query")
	}
	m, cmd = send(m, searchTickMsg{seq: m.searchSeq})
	if cmd == nil {
		t.Fatal("current tick did not query the prompt index")
	}
	m, _ = send(m, cmd())
	if got := visibleIDs(m); got != "cccc" {
		t.Fatalf("prompt hit not merged: %q", got)
	}
	if m.rows[m.cursor].snippet == "" && !strings.Contains(stripStyle(m.View()), "zebra") {
		t.Error("snippet not shown")
	}
	// Same text again: no second query.
	if _, cmd = send(m, searchTickMsg{seq: m.searchSeq}); cmd != nil {
		t.Error("re-queried for unchanged text")
	}
}

// ---------------------------------------------------------------------------
// Curation.
// ---------------------------------------------------------------------------

func TestMarkAndBulkArchive(t *testing.T) {
	m, db := dbModel(t)
	m.view = viewFlat
	m.rebuild()
	m = moveTo(t, m, "aaaa1111")
	m = press(m, "m") // marks aaaa, advances to bbbb
	m = press(m, "m") // marks bbbb
	if len(m.marks) != 2 {
		t.Fatalf("marks = %v", m.marks)
	}
	if !strings.Contains(stripStyle(m.View()), "2 marked") {
		t.Error("mark count missing from header")
	}
	if !strings.Contains(stripStyle(m.View()), "•") {
		t.Error("marked rows show no marker")
	}

	m = press(m, "a")
	if m.statusErr {
		t.Fatal(m.status)
	}
	for _, id := range []string{"aaaa1111", "bbbb2222"} {
		if !mustGet(t, db, id).Archived {
			t.Errorf("%s not archived", id)
		}
	}
	if mustGet(t, db, "cccc3333").Archived {
		t.Error("unmarked session archived")
	}
	if len(m.marks) != 0 {
		t.Error("marks should clear after a bulk action")
	}
	if got := visibleIDs(m); got != "cccc" {
		t.Errorf("archived rows still listed: %q", got)
	}
}

// `a` on an archived session (reached via the archived filter) restores it.
func TestArchiveToggles(t *testing.T) {
	m, db := dbModel(t)
	m = press(m, "v")
	m = press(m, "v") // flat: no collapsed groups in the way
	for filterName(m.filter) != "archived" {
		m = keyType(m, tea.KeyTab)
	}
	m = moveTo(t, m, "eeee5555")
	m = press(m, "a")
	if mustGet(t, db, "eeee5555").Archived {
		t.Fatal("a did not unarchive")
	}
}

func TestDoneToggle(t *testing.T) {
	m, db := dbModel(t)
	m.view = viewFlat
	m.rebuild()
	m = moveTo(t, m, "bbbb2222")
	m = press(m, "d")
	if mustGet(t, db, "bbbb2222").DoneAt == 0 {
		t.Fatal("d did not mark done")
	}
	if strings.Contains(visibleIDs(m), "bbbb") {
		t.Error("done session still in the active view")
	}
}

// `/pr:merged` then `A` is how shipped work gets put away in one go, and it
// must ask first.
func TestArchiveVisibleConfirms(t *testing.T) {
	m, db := dbModel(t)
	m = press(m, "/")
	m = typeText(m, "pr:merged")
	m = keyType(m, tea.KeyEnter)

	m = press(m, "A")
	if m.confirm == nil || !strings.Contains(m.View(), "archive 1 session") {
		t.Fatal("A did not ask for confirmation")
	}
	m = press(m, "n")
	if m.confirm != nil || mustGet(t, db, "bbbb2222").Archived {
		t.Fatal("n should cancel")
	}

	m = press(m, "A")
	m = press(m, "y")
	if !mustGet(t, db, "bbbb2222").Archived {
		t.Fatal("y did not archive")
	}
	for _, id := range []string{"aaaa1111", "cccc3333"} {
		if mustGet(t, db, id).Archived {
			t.Errorf("%s archived but did not match the search", id)
		}
	}
}

func TestRenameFlow(t *testing.T) {
	m, db := dbModel(t)
	m = moveTo(t, m, "cccc3333")

	m = press(m, "R")
	if m.input == nil || m.input.text != "Charlie" {
		t.Fatalf("rename not prefilled: %+v", m.input)
	}
	// Accepting the prefill unchanged must not pin the AI title.
	m = keyType(m, tea.KeyEnter)
	if mustGet(t, db, "cccc3333").UserTitle != "" {
		t.Fatal("unchanged rename wrote an override")
	}

	m = press(m, "R")
	m = keyType(m, tea.KeyCtrlU)
	m = typeText(m, "Rate card UI")
	m = keyType(m, tea.KeyBackspace)
	m = typeText(m, "X")
	m = keyType(m, tea.KeyEnter)
	if got := mustGet(t, db, "cccc3333").UserTitle; got != "Rate card UX" {
		t.Fatalf("user title = %q", got)
	}
	if cursorID(t, m) != "cccc3333" {
		t.Error("cursor moved off the renamed session")
	}
	if !strings.Contains(stripStyle(m.View()), "Rate card UX") {
		t.Error("new title not shown")
	}

	// esc abandons an edit.
	m = press(m, "R")
	m = typeText(m, "junk")
	m = keyType(m, tea.KeyEsc)
	if got := mustGet(t, db, "cccc3333").UserTitle; got != "Rate card UX" {
		t.Errorf("esc still saved: %q", got)
	}
}

func TestNoteFlow(t *testing.T) {
	m, db := dbModel(t)
	m = moveTo(t, m, "aaaa1111")
	m = press(m, "n")
	m = typeText(m, "blocked on vendor")
	m = keyType(m, tea.KeyEnter)
	if got := mustGet(t, db, "aaaa1111").Notes; got != "blocked on vendor" {
		t.Fatalf("note = %q", got)
	}
	if !strings.Contains(stripStyle(m.View()), "note  blocked on vendor") {
		t.Error("note not shown in the detail pane")
	}
}

// ---------------------------------------------------------------------------
// Refresh.
// ---------------------------------------------------------------------------

// A refresh swaps the whole list; the cursor, marks and search must not
// notice.
func TestRefreshPreservesState(t *testing.T) {
	m := flatModel()
	m = moveTo(t, m, "bbbb2222")
	m.marks["cccc3333"] = true
	m.search = "work"
	m.rebuild()

	fresh := richFixture()
	// A new session appears at the top; bbbb's row index shifts.
	fresh = append([]ledger.Session{{SessionID: "ffff6666", Cwd: "/repo/f", Title: "Foxtrot work",
		State: "live", LastSeen: time.Now().UnixMilli()}}, fresh...)
	m, cmd := send(m, loadedMsg{list: fresh, gen: m.gen})
	if cmd != nil {
		t.Error("no db: refresh should not reschedule")
	}
	if cursorID(t, m) != "bbbb2222" {
		t.Errorf("cursor jumped to %s", cursorID(t, m))
	}
	if !m.marks["cccc3333"] || m.search != "work" {
		t.Error("refresh lost marks or search")
	}
	if got := visibleIDs(m); got != "ffff,aaaa,bbbb" {
		t.Errorf("refreshed list = %q", got)
	}

	// A refresh begun before a write must not overwrite it.
	stale := loadedMsg{list: richFixture()[:1], gen: m.gen - 1}
	m, _ = send(m, stale)
	if strings.Contains(visibleIDs(m), "bbbb") == false {
		t.Error("stale refresh was applied")
	}
}

func TestRefreshTickReloadsFromDB(t *testing.T) {
	m, db := dbModel(t)
	m = moveTo(t, m, "cccc3333")
	if err := db.SetUserTitle("cccc3333", "renamed elsewhere"); err != nil {
		t.Fatal(err)
	}
	m, cmd := send(m, refreshTickMsg{})
	if cmd == nil {
		t.Fatal("tick did not start a reload")
	}
	m, next := send(m, cmd())
	if next == nil {
		t.Error("reload did not schedule the next tick")
	}
	if !strings.Contains(stripStyle(m.View()), "renamed elsewhere") {
		t.Error("external change not picked up")
	}
	if cursorID(t, m) != "cccc3333" {
		t.Error("cursor moved on refresh")
	}
}

// ---------------------------------------------------------------------------
// Rendering and outward actions.
// ---------------------------------------------------------------------------

func TestBadgesAndDetail(t *testing.T) {
	m := flatModel()
	m.width = 160
	view := stripStyle(m.View())
	for _, want := range []string{"PR✓ b · Beta work", "PR◐ c · Charlie"} {
		if !strings.Contains(view, want) {
			t.Errorf("row badge %q missing", want)
		}
	}
	m = moveTo(t, m, "bbbb2222")
	view = stripStyle(m.View())
	for _, want := range []string{"bbbb2222", "first ", "last ", "merged · approved", "https://github.com/o/b/pull/1"} {
		if !strings.Contains(view, want) {
			t.Errorf("detail missing %q", want)
		}
	}
	m = moveTo(t, m, "aaaa1111")
	if !strings.Contains(stripStyle(m.View()), "feature rate-card  ·  task T-042") {
		t.Error("feature/task missing from detail")
	}

	for filterName(m.filter) != "done" {
		m = keyType(m, tea.KeyTab)
	}
	if !strings.Contains(stripStyle(m.View()), "done     ") {
		t.Error("done badge missing from row")
	}
}

// Badges ride inside the name column, so the message column must still line
// up between rows with and without one.
func TestBadgeKeepsMessagesAligned(t *testing.T) {
	s := richFixture()
	s[0].LastMsg = "first message"
	s[1].LastMsg = "second message"
	m := newModel(s, "")
	m.view = viewFlat
	m.rebuild()
	col := -1
	for _, line := range listRows(stripStyle(m.View())) {
		for _, msg := range []string{"first message", "second message"} {
			if at := strings.Index(line, msg); at >= 0 {
				w := len([]rune(line[:at]))
				if col >= 0 && w != col {
					t.Errorf("message column jumps: %d vs %d", col, w)
				}
				col = w
			}
		}
	}
	if col < 0 {
		t.Fatal("no messages rendered")
	}
}

func TestCopyResume(t *testing.T) {
	var got string
	orig := clipboardFn
	clipboardFn = func(s string) (string, error) { got = s; return "test", nil }
	t.Cleanup(func() { clipboardFn = orig })

	m := moveTo(t, flatModel(), "aaaa1111")
	m = press(m, "y")
	if got != "cd '/repo/a' && claude --resume aaaa1111" {
		t.Errorf("copied %q", got)
	}
	if m.statusErr {
		t.Error(m.status)
	}
}

func TestOpenPRAndShell(t *testing.T) {
	var opened, shellDir string
	oo, os_ := openURLFn, spawnShellFn
	openURLFn = func(u string) error { opened = u; return nil }
	spawnShellFn = func(d string) (string, error) { shellDir = d; return "test", nil }
	t.Cleanup(func() { openURLFn, spawnShellFn = oo, os_ })

	dir := t.TempDir()
	fx := richFixture()
	fx[1].Cwd = dir
	m := newModel(fx, "")
	m.view = viewFlat
	m.rebuild()
	m = moveTo(t, m, "bbbb2222")
	m = press(m, "o")
	if opened != "https://github.com/o/b/pull/1" {
		t.Errorf("opened %q", opened)
	}
	m = press(m, "c")
	if shellDir != dir {
		t.Errorf("shell in %q", shellDir)
	}

	m = moveTo(t, m, "aaaa1111")
	opened = ""
	m = press(m, "o")
	if opened != "" || !m.statusErr {
		t.Error("o without a PR should explain, not open")
	}
}

func TestHelpOverlay(t *testing.T) {
	m := press(newModel(richFixture(), ""), "?")
	view := m.View()
	for _, want := range []string{"rename", "toggle archived", "cycle sort"} {
		if !strings.Contains(view, want) {
			t.Errorf("help missing %q", want)
		}
	}
	m = press(m, "x")
	if m.showHelp {
		t.Error("any key should close help")
	}
}

func TestEscUnwinds(t *testing.T) {
	m := flatModel()
	m.marks["aaaa1111"] = true
	m.search = "work"
	m.rebuild()
	m, cmd := send(m, tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.marks) != 0 || m.search != "work" || cmd != nil {
		t.Fatal("first esc should only clear marks")
	}
	m, _ = send(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.search != "" {
		t.Fatal("second esc should clear the search")
	}
	if _, cmd = send(m, tea.KeyMsg{Type: tea.KeyEsc}); cmd == nil {
		t.Fatal("third esc should quit")
	}
}

// ---------------------------------------------------------------------------
// Task integration.
// ---------------------------------------------------------------------------

func TestTaskSummary(t *testing.T) {
	m := flatModel()
	m.taskCmd = `printf 'summary of %s\nline two\n' {task}`
	m = moveTo(t, m, "bbbb2222")
	m, cmd := send(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")}) // onto aaaa (T-042)
	if cursorID(t, m) != "aaaa1111" {
		t.Fatalf("cursor on %s", cursorID(t, m))
	}
	if cmd == nil {
		t.Fatal("no task fetch started")
	}
	if !strings.Contains(stripStyle(m.View()), "loading") {
		t.Error("pending fetch not shown")
	}
	// Moving within the same task must not start a second fetch.
	if _, again := send(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")}); again != nil {
		t.Error("task fetched twice")
	}
	m, _ = send(m, cmd())
	view := stripStyle(m.View())
	if !strings.Contains(view, "summary of T-042") || !strings.Contains(view, "line two") {
		t.Errorf("task summary missing:\n%s", view)
	}
}

// Template values are shell-quoted, so a hostile task id is inert.
func TestTemplateQuoting(t *testing.T) {
	out, err := runTemplate(`printf '%s|%s' {task} {msg}`,
		map[string]string{"task": "T-1; echo pwned", "msg": "it's $(done)"}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if out != "T-1; echo pwned|it's $(done)" {
		t.Errorf("got %q", out)
	}
	// A user who quotes the placeholder themselves — the natural way to write
	// a message argument — must get the same value, and still no execution.
	for _, tmpl := range []string{
		`printf '%s|%s' "{task}" "{msg}"`,
		`printf '%s|%s' '{task}' '{msg}'`,
		`printf '%s|%s' "{task}" "{msg}"'' # {task}`,
	} {
		out, err := runTemplate(tmpl,
			map[string]string{"task": "T-1; echo pwned", "msg": "it's $(echo pwned)`echo pwned`"}, time.Second)
		if err != nil {
			t.Fatalf("%s: %v", tmpl, err)
		}
		if out != "T-1; echo pwned|it's $(echo pwned)`echo pwned`" {
			t.Errorf("%s: got %q", tmpl, out)
		}
	}
	if _, err := runTemplate("sleep 5", nil, 100*time.Millisecond); err == nil ||
		!strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout not enforced: %v", err)
	}
}

func TestTaskLog(t *testing.T) {
	m := moveTo(t, flatModel(), "aaaa1111")
	m = press(m, "L")
	if !m.statusErr {
		t.Fatal("L without a log command should explain")
	}
	logFile := filepath.Join(t.TempDir(), "log")
	m.taskLogCmd = `printf '%s %s' {task} {msg} > ` + shellQuote(logFile)
	m = press(m, "L")
	if m.input == nil {
		t.Fatal("L did not prompt")
	}
	m = typeText(m, "shipped it")
	m, cmd := send(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("no log command run")
	}
	m, _ = send(m, cmd())
	if m.statusErr {
		t.Fatal(m.status)
	}
	b, _ := os.ReadFile(logFile)
	if string(b) != "T-042 shipped it" {
		t.Errorf("log got %q", b)
	}
}

// When the recorded cwd is gone and a stand-in was found, enter resumes there
// and says so loudly; the detail pane names the stand-in beforehand.
func TestResumeNoteShown(t *testing.T) {
	var spawned bool
	var spawnedIn string
	orig := spawnResumeFn
	spawnResumeFn = func(dir string, _ ledger.Session) (string, error) {
		spawned, spawnedIn = true, dir
		return "test", nil
	}
	t.Cleanup(func() { spawnResumeFn = orig })

	m := moveTo(t, flatModel(), "aaaa1111")
	m.resumeDirs["aaaa1111"] = resumeDir{dir: "/repo/a2", note: "/repo/a is gone; resuming in /repo/a2"}
	if !strings.Contains(stripStyle(m.View()), "cwd missing — resumes in /repo/a2") {
		t.Error("detail does not name the stand-in directory")
	}
	m = press(m, "enter")
	if !spawned || !m.statusErr || !strings.Contains(m.status, "resuming in /repo/a2") {
		t.Errorf("note not surfaced: spawned=%v status=%q", spawned, m.status)
	}
	if spawnedIn != "/repo/a2" {
		t.Errorf("window opened in %q, not the stand-in the note names", spawnedIn)
	}

	// No stand-in: refuse with the reason rather than spawn a doomed window.
	spawned = false
	m = moveTo(t, m, "cccc3333")
	m = press(m, "enter")
	if spawned || !strings.Contains(m.status, "no longer exists") {
		t.Errorf("missing cwd not refused: spawned=%v status=%q", spawned, m.status)
	}
}
