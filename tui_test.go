package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

func fixture() []ledger.Session {
	return []ledger.Session{
		{SessionID: "aaaa1111", Cwd: "/repo/a", RepoRoot: "/repo/a",
			Title: "Alpha work", State: "crashed", LastSeen: 1_700_000_000_000},
		{SessionID: "bbbb2222", Cwd: "/repo/a/.claude/worktrees/wt", RepoRoot: "/repo/a",
			WorktreeRoot: "/repo/a/.claude/worktrees/wt", IsWorktree: true,
			Title: "Beta work", State: "live", LastSeen: 1_700_000_100_000},
		{SessionID: "cccc3333", Cwd: "/repo/b", RepoRoot: "/repo/b",
			Title: "Gamma work", State: "ended", LastSeen: 1_600_000_000_000},
	}
}

func withMessages() []ledger.Session {
	s := fixture()
	s[0].LastMsg = "why is the retry loop firing twice"
	s[1].LastMsg = "ship it"
	return s
}

func press(m model, key string) model {
	var msg tea.Msg
	switch key {
	case "up":
		msg = tea.KeyMsg{Type: tea.KeyUp}
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
	next, _ := m.Update(msg)
	return next.(model)
}

// The cursor can rest on a group header (enter/space toggles it), so a header
// under the cursor must render as selected — otherwise navigating onto one
// looks like the selection disappeared.
func TestHeaderHighlightedWhenSelected(t *testing.T) {
	m := newModel(fixture(), "")
	if m.cursor == 0 {
		t.Fatal("cursor should open on a session, not the first header")
	}

	m = press(m, "k") // move up onto the header
	if !m.rows[m.cursor].isHeader {
		t.Fatalf("expected cursor on a header, got row %d", m.cursor)
	}

	label := m.rows[m.cursor].label
	plain := stripStyle(m.View())
	if !strings.Contains(plain, strings.TrimSpace(label)) {
		t.Fatalf("header %q missing from view", label)
	}
	// stySelected sets a background; styRepo does not. Look for the rendered
	// selected form of this specific label rather than any styling at all.
	if !strings.Contains(m.View(), stySelected.Render(" "+label+" ")) {
		t.Error("header under cursor is not rendered with the selected style")
	}
}

func TestSessionRowStillHighlighted(t *testing.T) {
	m := newModel(fixture(), "")
	if m.rows[m.cursor].isHeader {
		t.Fatal("expected cursor on a session")
	}
	if !strings.Contains(m.View(), "▸") {
		t.Error("selected session row marker missing")
	}
}

// Collapsing hides rows, not sessions; the count must not change.
func TestCollapseDoesNotChangeCount(t *testing.T) {
	m := newModel(fixture(), "")
	before := m.matched
	m = press(m, "z") // collapse all
	if m.matched != before {
		t.Errorf("session count changed on collapse: %d -> %d", before, m.matched)
	}
	for _, r := range m.rows {
		if !r.isHeader {
			t.Error("expected only headers after collapse-all")
			break
		}
	}
}

// A group with a live or crashed session must open by default; pure history
// stays collapsed.
func TestInterestingGroupsStartExpanded(t *testing.T) {
	m := newModel(fixture(), "")
	if m.collapsed["/repo/a"] {
		t.Error("/repo/a has live+crashed sessions and should start expanded")
	}
	if !m.collapsed["/repo/b"] {
		t.Error("/repo/b is only ended history and should start collapsed")
	}
}

// Search must reveal matches even inside collapsed groups.
func TestSearchOverridesCollapse(t *testing.T) {
	m := newModel(fixture(), "")
	m.search = "gamma"
	m.rebuild()
	found := false
	for _, r := range m.rows {
		if !r.isHeader && r.sess.SessionID == "cccc3333" {
			found = true
		}
	}
	if !found {
		t.Error("search did not reveal a match inside a collapsed group")
	}
}

// The last thing the user typed rides on the row beside the title — that pairing
// is the whole point of showing it inline.
func TestLastMessageOnRow(t *testing.T) {
	m := newModel(withMessages(), "")
	plain := stripStyle(m.View())
	for _, want := range []string{"why is the retry loop firing twice", "ship it"} {
		if !strings.Contains(plain, want) {
			t.Errorf("last message %q missing from the list", want)
		}
	}
	for _, line := range strings.Split(plain, "\n") {
		if strings.Contains(line, "Alpha work") && !strings.Contains(line, "retry loop") {
			t.Error("message is not on the same line as its session name")
		}
	}
}

// Messages align in a column: a ragged left edge makes the list far harder to
// scan than the padding costs.
func TestMessageColumnAligned(t *testing.T) {
	m := newModel(withMessages(), "")
	m.width, m.height = 120, 40
	plain := stripStyle(m.View())

	col := -1
	for _, line := range listRows(plain) {
		for _, msg := range []string{"why is the retry loop", "ship it"} {
			at := strings.Index(line, msg)
			if at < 0 {
				continue
			}
			// Byte offset != column: ▸ and · are multi-byte.
			at = lipgloss.Width(line[:at])
			if col >= 0 && at != col {
				t.Errorf("message column jumps: %d vs %d", col, at)
			}
			col = at
		}
	}
	if col < 0 {
		t.Fatal("no messages rendered")
	}
}

// listRows keeps the session rows and drops the header, detail pane and footer,
// which have their own layouts.
func listRows(view string) []string {
	var out []string
	for _, line := range strings.Split(view, "\n") {
		for _, state := range []string{"live", "crashed", "ended", "parked"} {
			if strings.Contains(line, state+"  ") {
				out = append(out, line)
				break
			}
		}
	}
	return out
}

// A row must never outgrow the terminal, or every line wraps and the list
// becomes unreadable.
func TestRowFitsWidth(t *testing.T) {
	long := strings.Repeat("some very long message text ", 20)
	sessions := fixture()
	sessions[0].LastMsg = long
	sessions[0].Title = strings.Repeat("LongTitle", 10)

	for _, w := range []int{60, 80, 120, 200} {
		m := newModel(sessions, "")
		m.width, m.height = w, 40
		rows := listRows(stripStyle(m.View()))
		if len(rows) == 0 {
			t.Fatalf("width %d: no rows rendered", w)
		}
		for _, line := range rows {
			if got := lipgloss.Width(line); got > w {
				t.Errorf("width %d: row is %d columns: %q", w, got, line)
			}
		}
	}
}

// Search covers the message too: what you typed is often the only phrase you
// remember about a session.
func TestSearchMatchesLastMessage(t *testing.T) {
	m := newModel(withMessages(), "")
	m.search = "retry loop"
	m.rebuild()
	if m.matched != 1 {
		t.Fatalf("matched %d sessions, want 1", m.matched)
	}
}

// Sessions with no message must not gain a stray separator or padding.
func TestNoMessageLeavesRowUnchanged(t *testing.T) {
	m := newModel(fixture(), "")
	name, msg := m.nameAndMessage("Alpha work", "")
	if msg != "" {
		t.Errorf("invented a message: %q", msg)
	}
	if name != "Alpha work" {
		t.Errorf("name padded with no message to align to: %q", name)
	}
}

// Worktree sessions group under the parent repo, so the row must name the
// worktree or sibling worktrees look identical.
func TestWorktreeNamedOnRow(t *testing.T) {
	m := newModel(fixture(), "")
	if !strings.Contains(stripStyle(m.View()), "wt · Beta work") {
		t.Error("worktree name missing from session row")
	}
}
