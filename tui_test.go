package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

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

// Worktree sessions group under the parent repo, so the row must name the
// worktree or sibling worktrees look identical.
func TestWorktreeNamedOnRow(t *testing.T) {
	m := newModel(fixture(), "")
	if !strings.Contains(stripStyle(m.View()), "wt · Beta work") {
		t.Error("worktree name missing from session row")
	}
}
