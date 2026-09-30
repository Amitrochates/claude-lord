package main

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/query"
)

// Messages and key handling for the picker; see tui.go for the model.

// ---------------------------------------------------------------------------
// Messages.
// ---------------------------------------------------------------------------

type refreshTickMsg struct{}

// loadedMsg carries a background re-read of the ledger. gen is the model's
// generation when the read began; see model.gen.
type loadedMsg struct {
	list []ledger.Session
	err  error
	gen  int
}

type searchTickMsg struct{ seq int }

type hitsMsg struct {
	text string
	hits map[string]ledger.PromptHit
	err  error
}

func refreshTick() tea.Cmd {
	return tea.Tick(refreshEvery, func(time.Time) tea.Msg { return refreshTickMsg{} })
}

// loadAll reads the whole ledger. Archived rows are loaded too: the archived
// filter and state:archived must reach them, and filtering a few hundred rows
// in memory is cheaper than a query per filter change.
func loadAll(db *ledger.DB) ([]ledger.Session, error) {
	return db.ListWith(ledger.ListOpts{IncludeArchived: true})
}

func (m model) Init() tea.Cmd {
	var cmds []tea.Cmd
	if m.db != nil {
		cmds = append(cmds, refreshTick())
	}
	if c := m.fetchTaskIfNeeded(); c != nil {
		cmds = append(cmds, c)
	}
	return tea.Batch(cmds...)
}

// Update dispatches, then prepares what the detail pane needs for wherever the
// selection landed — the task summary fetch, and the stand-in directory for a
// session whose cwd is gone. Doing it here rather than in every key handler
// means no movement path can forget to, and View never does I/O beyond a stat.
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	if s, ok := next.current(); ok {
		next.resumeDirFor(s)
	}
	if tc := next.fetchTaskIfNeeded(); tc != nil {
		cmd = tea.Batch(cmd, tc)
	}
	return next, cmd
}

func (m model) update(msg tea.Msg) (model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case refreshTickMsg:
		if m.db == nil {
			return m, nil
		}
		db, gen := m.db, m.gen
		return m, func() tea.Msg {
			list, err := loadAll(db)
			return loadedMsg{list: list, err: err, gen: gen}
		}

	case loadedMsg:
		// A failed refresh keeps the last good list: stale badges beat an
		// empty screen, and the next tick retries.
		if msg.err == nil && msg.gen == m.gen {
			m.all = msg.list
			m.resumeDirs = map[string]resumeDir{} // a worktree may have come back
			m.rebuild()
		}
		if m.db == nil {
			return m, nil
		}
		return m, refreshTick()

	case searchTickMsg:
		if msg.seq != m.searchSeq {
			return m, nil // superseded by a later keystroke
		}
		return m, m.searchPrompts()

	case hitsMsg:
		if msg.err != nil {
			m.setErr("prompt search: " + msg.err.Error())
			return m, nil
		}
		if msg.text == query.Parse(m.search).Text() {
			m.hits, m.hitsFor = msg.hits, msg.text
			m.rebuild()
		}
		return m, nil

	case taskMsg:
		m.tasks[msg.task] = &taskSummary{lines: msg.lines, err: msg.err}
		return m, nil

	case taskLogMsg:
		if msg.err != nil {
			m.setErr("task log: " + msg.err.Error())
		} else {
			m.setOK("logged to " + msg.task)
		}
		delete(m.tasks, msg.task) // the summary likely changed; re-fetch it
		return m, nil

	case tea.KeyMsg:
		switch {
		case m.showHelp:
			m.showHelp = false // any key closes the overlay
			return m, nil
		case m.confirm != nil:
			return m.confirmKey(msg)
		case m.input != nil:
			return m.inputKey(msg)
		case m.inSearch:
			return m.searchKey(msg)
		}
		return m.normalKey(msg)
	}
	return m, nil
}

// searchPrompts queries the prompt index for the current free text, unless
// the hits already on hand are for exactly that text.
func (m *model) searchPrompts() tea.Cmd {
	text := query.Parse(m.search).Text()
	if text == m.hitsFor {
		return nil
	}
	if text == "" || m.db == nil {
		m.hits, m.hitsFor = nil, ""
		m.rebuild()
		return nil
	}
	db := m.db
	return func() tea.Msg {
		hits, err := db.SearchPrompts(text, 0)
		return hitsMsg{text: text, hits: hits, err: err}
	}
}

// searchChanged re-filters immediately on session fields and schedules the
// prompt-index query for when typing pauses.
func (m *model) searchChanged() tea.Cmd {
	m.rebuild()
	m.searchSeq++
	seq := m.searchSeq
	return tea.Tick(searchDebounce, func(time.Time) tea.Msg { return searchTickMsg{seq: seq} })
}

func (m model) searchKey(msg tea.KeyMsg) (model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEnter:
		m.inSearch = false
		return m, nil
	case tea.KeyEsc:
		m.inSearch = false
		m.search = ""
		return m, m.searchChanged()
	default:
		next, ok := editLine(m.search, msg)
		if !ok || next == m.search {
			return m, nil
		}
		m.search = next
		return m, m.searchChanged()
	}
}

// editLine applies one keystroke to a single-line text field and reports
// whether the key was an editing key at all.
func editLine(s string, msg tea.KeyMsg) (string, bool) {
	switch msg.Type {
	case tea.KeyBackspace:
		// Rune-wise: byte-slicing would split a multi-byte character.
		if r := []rune(s); len(r) > 0 {
			return string(r[:len(r)-1]), true
		}
		return s, true
	case tea.KeyCtrlU:
		return "", true
	case tea.KeyCtrlW:
		t := strings.TrimRight(s, " ")
		if i := strings.LastIndex(t, " "); i >= 0 {
			return t[:i+1], true
		}
		return "", true
	case tea.KeySpace:
		return s + " ", true
	case tea.KeyRunes:
		return s + string(msg.Runes), true
	}
	return s, false
}

func (m model) normalKey(msg tea.KeyMsg) (model, tea.Cmd) {
	// A status line describes the last action; any new key makes it stale.
	m.status, m.statusErr = "", false

	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "esc":
		// Unwind one layer at a time: marks, then search, then the picker.
		switch {
		case len(m.marks) > 0:
			m.marks = map[string]bool{}
		case m.search != "":
			m.search = ""
			return m, m.searchChanged()
		default:
			return m, tea.Quit
		}
	case "j", "down":
		if m.cursor < len(m.rows)-1 {
			m.cursor++
		}
	case "k", "up":
		if m.cursor > 0 {
			m.cursor--
		}
	case "g", "home":
		m.cursor = 0
	case "G", "end":
		m.cursor = max(0, len(m.rows)-1)
	case "pgdown", "ctrl+d":
		m.cursor = max(0, min(len(m.rows)-1, m.cursor+m.listHeight()/2))
	case "pgup", "ctrl+u":
		m.cursor = max(0, m.cursor-m.listHeight()/2)
	case "tab", "shift+tab":
		step := 1
		if msg.String() == "shift+tab" {
			step = len(filterCycle) - 1
		}
		i := max(indexOf(filterCycle, m.filter), 0)
		if indexOf(filterCycle, m.filter) < 0 {
			step = 0 // an unknown initial filter (ui <typo>) steps to the default
		}
		m.filter = filterCycle[(i+step)%len(filterCycle)]
		m.rebuild()
	case "s":
		m.sort = (m.sort + 1) % sortKey(len(sortNames))
		m.rebuild()
	case "v":
		m.view = (m.view + 1) % viewKind(len(viewNames))
		m.rebuild()
	case "/":
		m.inSearch = true
	case "?":
		m.showHelp = true
	case " ", "h", "l", "left", "right":
		// Toggle the group the cursor sits in (header or member).
		if key := m.currentGroupKey(); key != "" {
			m.collapsed[key] = !m.collapsed[key]
			m.rebuild()
		}
	case "z":
		// Collapse everything — fastest way back to a readable overview.
		for k := range m.collapsed {
			m.collapsed[k] = true
		}
		m.rebuild()
	case "enter":
		if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].isHeader {
			key := m.rows[m.cursor].key
			m.collapsed[key] = !m.collapsed[key]
			m.rebuild()
			return m, nil
		}
		// Launch into its own window and stay here: restoring one session
		// should not cost you the list of the others.
		if s, ok := m.current(); ok {
			m.resumeInWindow(s)
		}
	case "r":
		// Escape hatch for when no window can be opened (bare tty, ssh
		// without tmux) — the old behaviour: hand this terminal over.
		if s, ok := m.current(); ok {
			m.chosen = &s
			return m, tea.Quit
		}

	// Curation.
	case "m":
		if s, ok := m.current(); ok {
			if m.marks[s.SessionID] {
				delete(m.marks, s.SessionID)
			} else {
				m.marks[s.SessionID] = true
			}
			// Advance, so marking a run of rows is m-m-m rather than m-j-m-j.
			if m.cursor < len(m.rows)-1 {
				m.cursor++
			}
		}
	case "a":
		m.toggleFlag(flagArchive)
	case "d":
		m.toggleFlag(flagDone)
	case "A":
		m.confirmArchiveVisible()
	case "R":
		if s, ok := m.current(); ok {
			prefill := s.UserTitle
			if prefill == "" {
				prefill = s.DisplayTitle()
			}
			m.input = &textInput{kind: inputRename, label: "rename", text: prefill, id: s.SessionID}
		}
	case "n":
		if s, ok := m.current(); ok {
			m.input = &textInput{kind: inputNote, label: "note", text: s.Notes, id: s.SessionID}
		}
	case "L":
		m.startTaskLog()

	// Actions that reach outside the process.
	case "o":
		m.openPR()
	case "y":
		m.copyResume()
	case "c":
		m.openShell()
	}
	return m, nil
}

func indexOf(list []string, v string) int {
	for i, s := range list {
		if s == v {
			return i
		}
	}
	return -1
}

func (m *model) setOK(s string)  { m.status, m.statusErr = s, false }
func (m *model) setErr(s string) { m.status, m.statusErr = s, true }
