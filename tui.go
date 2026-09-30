package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/query"
)

// The picker is split by concern: this file holds the model, list building and
// key dispatch; tui_view.go renders; tui_actions.go holds everything that
// writes to the ledger or reaches outside the process.

// ---------------------------------------------------------------------------
// Styles. Colours are ANSI-256 indices so they adapt to the terminal theme
// rather than fighting it.
// ---------------------------------------------------------------------------

var (
	styHeader   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	styRepo     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("14"))
	styDim      = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	stySelected = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("12"))
	styGoal     = lipgloss.NewStyle().Foreground(lipgloss.Color("7"))
	styWarn     = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	styOK       = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	styFooter   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styMark     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("13"))
	styNote     = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
)

func stateStyle(state string) lipgloss.Style {
	switch state {
	case "live":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("10")) // green
	case "crashed":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("9")) // red
	case "parked":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("11")) // yellow
	case "done":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("6")) // cyan
	default:
		return styDim
	}
}

// row is either a group header or a session.
type row struct {
	isHeader bool
	label    string
	key      string // group key, for headers
	sess     ledger.Session
	// snippet is the prompt-history excerpt that matched, set only when that
	// is the sole reason the session is on screen — otherwise the row would
	// be showing a hit whose cause the user cannot see.
	snippet string
	hits    int // matching prompts behind snippet
}

// Sort orders, cycled with `s`. Last-active is the default because "what was I
// just doing" is the question the picker is opened to answer.
type sortKey int

const (
	sortActive sortKey = iota
	sortFirstSeen
	sortTitle
	sortState
)

var sortNames = []string{"last active", "first seen", "title", "state"}

// Groupings, cycled with `v`. Repo is the default hierarchy; feature regroups
// the same sessions by the workspace they belong to, which spans repos; flat
// drops headers entirely, for sorting across everything.
type viewKind int

const (
	viewRepo viewKind = iota
	viewFeature
	viewFlat
)

var viewNames = []string{"repo", "feature", "flat"}

// filterCycle is what `tab` steps through. "" is the default working set —
// everything not finished or put away, INCLUDING ended sessions: ended is the
// normal resting state of most work, so hiding it would hide most of the list.
var filterCycle = []string{"", "crashed", "live", "parked", "ended", "done", "archived"}

func filterName(f string) string {
	if f == "" {
		return "active"
	}
	return f
}

// How often the picker re-reads the ledger. The reconciler runs every 60s and
// hooks write on every turn; five seconds keeps badges honest without the
// refresh ever being noticeable.
const refreshEvery = 5 * time.Second

// Prompt search waits this long after the last keystroke. Session fields are
// matched in memory on every keystroke; only the index query is deferred.
const searchDebounce = 150 * time.Millisecond

type model struct {
	// db stays open for the picker's lifetime: it serves the auto-refresh,
	// prompt search and curation writes. nil in tests that need none of them.
	db *ledger.DB

	all       []ledger.Session
	rows      []row
	cursor    int
	filter    string // one of filterCycle
	search    string
	inSearch  bool
	sort      sortKey
	view      viewKind
	width     int
	height    int
	chosen    *ledger.Session
	status    string
	statusErr bool
	collapsed map[string]bool // group key -> collapsed
	// matched counts sessions passing the current filter/search, independent of
	// whether their group is collapsed — collapsing hides rows, not sessions.
	matched    int
	matchedIDs []string

	marks map[string]bool // session id -> marked for a bulk action

	// Prompt-history hits for hitsFor (a query.Text()). Used only while
	// hitsFor still equals the live search text, so a slow result for an
	// older query can never leak into a newer one.
	hits      map[string]ledger.PromptHit
	hitsFor   string
	searchSeq int

	// gen increments on every synchronous reload. An auto-refresh started
	// before a write and landing after it would otherwise briefly resurrect
	// the pre-write state (an archived row reappearing for five seconds).
	gen int

	input    *textInput
	confirm  *confirmation
	showHelp bool

	// Task summary integration; see tui_actions.go.
	taskCmd    string
	taskLogCmd string
	tasks      map[string]*taskSummary

	// resumeDirs caches resolveResumeDir for sessions whose cwd is gone, so
	// the detail pane can name the stand-in without re-resolving per frame.
	resumeDirs map[string]resumeDir

	now func() time.Time
}

func newModel(sessions []ledger.Session, initialFilter string) model {
	m := model{
		all: sessions, filter: initialFilter,
		width: 120, height: 34,
		collapsed:  map[string]bool{},
		marks:      map[string]bool{},
		tasks:      map[string]*taskSummary{},
		resumeDirs: map[string]resumeDir{},
		taskCmd:    os.Getenv("CLAUDE_LORD_TASK_CMD"),
		taskLogCmd: os.Getenv("CLAUDE_LORD_TASK_LOG_CMD"),
		now:        time.Now,
	}
	m.rebuild()
	m.cursorToFirstSession()
	return m
}

// cursorToFirstSession opens on an actual session so the detail pane has
// something to show.
func (m *model) cursorToFirstSession() {
	for i, r := range m.rows {
		if !r.isHeader {
			m.cursor = i
			return
		}
	}
}

func groupKey(s ledger.Session) string {
	if s.RepoRoot != "" {
		return s.RepoRoot
	}
	return s.Cwd // non-git dirs group under their own path
}

// groupOf is the group s falls in under the current view. Feature keys carry a
// prefix so a feature named like a repo path cannot share its collapse state.
// A session with no feature stays with its repo: most work never gets a
// workspace, and an "(none)" bucket holding all of it would be useless.
func (m model) groupOf(s ledger.Session) string {
	if m.view == viewFeature && s.Feature != "" {
		return "feature:" + s.Feature
	}
	return groupKey(s)
}

// curatedVisible hides what the user has put away — archived and done
// sessions — unless the query explicitly asks for them. Shared by the picker's
// default filter and `list`, so both agree on what "everything" means.
func curatedVisible(s ledger.Session, q query.Query) bool {
	if s.Archived {
		return q.WantsArchived()
	}
	if s.DoneAt > 0 {
		return q.WantsDone()
	}
	return true
}

func (m model) inFilter(s ledger.Session, q query.Query) bool {
	switch m.filter {
	case "":
		return curatedVisible(s, q)
	case "archived":
		return s.Archived
	case "done":
		return s.DoneAt > 0 && (!s.Archived || q.WantsArchived())
	default:
		return s.State == m.filter && curatedVisible(s, q)
	}
}

func (m model) clock() time.Time {
	if m.now == nil {
		return time.Now()
	}
	return m.now()
}

// rebuild filters, sorts and groups sessions into display rows, keeping the
// cursor on the same session (or group) it was on.
//
// Grouping matters more than it looks: a repo can accumulate dozens of
// worktrees, so a flat list is unreadable by default. Repo -> worktree is the
// hierarchy that matches how the work is actually organised.
//
// Cost is one pass over the in-memory list plus a sort — no I/O — so it is
// safe to run on every keystroke with the whole ledger loaded.
func (m *model) rebuild() {
	keepID, keepGroup := "", ""
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		if r := m.rows[m.cursor]; r.isHeader {
			keepGroup = r.key
		} else {
			keepID, keepGroup = r.sess.SessionID, m.groupOf(r.sess)
		}
	}

	q := query.Parse(m.search)
	text := q.Text()
	var hits map[string]ledger.PromptHit
	var textOnly query.Query
	if text != "" && m.hitsFor == text {
		hits = m.hits
		textOnly = query.Parse(text)
	}
	now := m.clock()

	var matched []row
	for _, s := range m.all {
		if !m.inFilter(s, q) || !q.Match(s, now, hits) {
			continue
		}
		r := row{sess: s}
		if h, ok := hits[s.SessionID]; ok && !textOnly.Match(s, now, nil) {
			r.snippet, r.hits = h.Snippet, h.Count
		}
		matched = append(matched, r)
	}
	m.matched = len(matched)
	less := m.less()
	sort.SliceStable(matched, func(i, j int) bool { return less(matched[i].sess, matched[j].sess) })
	m.matchedIDs = make([]string, len(matched))
	for i, r := range matched {
		m.matchedIDs[i] = r.sess.SessionID
	}

	if m.view == viewFlat {
		m.rows = matched
	} else {
		m.rows = m.group(matched)
	}
	m.restoreCursor(keepID, keepGroup)
}

// group turns sorted rows into header+member rows. Because the input is
// already sorted, first-appearance order ranks groups by their best member —
// "most recently active repo first" under the default sort — except for the
// title sort, where groups are alphabetical too.
func (m *model) group(sorted []row) []row {
	groups := map[string][]row{}
	var order []string
	for _, r := range sorted {
		k := m.groupOf(r.sess)
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	labels := make(map[string]string, len(order))
	for _, k := range order {
		labels[k] = m.groupLabel(k, groups[k])
	}
	if m.sort == sortTitle {
		sort.SliceStable(order, func(i, j int) bool {
			return strings.ToLower(labels[order[i]]) < strings.ToLower(labels[order[j]])
		})
	}

	out := make([]row, 0, len(sorted)+len(order))
	for _, k := range order {
		list := groups[k]
		// First sight of a group decides its default: open if it holds live
		// or crashed work, collapsed if it is pure history. A long-lived
		// install accumulates hundreds of sessions, so an always-expanded list
		// is unusable; what needs attention stays open, history stays one
		// keypress away.
		if _, seen := m.collapsed[k]; !seen {
			m.collapsed[k] = !hasActive(list)
		}
		// A search should reveal what it matched, not hide it behind a
		// collapsed header.
		collapsed := m.collapsed[k] && m.search == ""
		marker := "▾ "
		if collapsed {
			marker = "▸ "
		}
		out = append(out, row{isHeader: true, key: k, label: marker + labels[k]})
		if !collapsed {
			out = append(out, list...)
		}
	}
	return out
}

func hasActive(list []row) bool {
	for _, r := range list {
		if r.sess.State == "live" || r.sess.State == "crashed" {
			return true
		}
	}
	return false
}

func (m *model) restoreCursor(id, group string) {
	found := false
	if id != "" {
		for i, r := range m.rows {
			if !r.isHeader && r.sess.SessionID == id {
				m.cursor, found = i, true
				break
			}
		}
	}
	// The session may now sit inside a collapsed group: land on its header
	// rather than jumping somewhere unrelated.
	if !found && group != "" {
		for i, r := range m.rows {
			if r.isHeader && r.key == group {
				m.cursor = i
				break
			}
		}
	}
	// Otherwise the row left the list (archived, filtered out); the clamped
	// index is the row that took its place, which is where the eye already is.
	if m.cursor >= len(m.rows) {
		m.cursor = max(0, len(m.rows)-1)
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
}

// less orders sessions for the current sort. Every order falls back to
// recency, so ties never shuffle between refreshes.
func (m model) less() func(a, b ledger.Session) bool {
	switch m.sort {
	case sortFirstSeen:
		return func(a, b ledger.Session) bool {
			if a.FirstSeen != b.FirstSeen {
				return a.FirstSeen > b.FirstSeen
			}
			return a.LastSeen > b.LastSeen
		}
	case sortTitle:
		return func(a, b ledger.Session) bool {
			ta, tb := strings.ToLower(a.DisplayTitle()), strings.ToLower(b.DisplayTitle())
			if ta != tb {
				return ta < tb
			}
			return a.LastSeen > b.LastSeen
		}
	case sortState:
		return func(a, b ledger.Session) bool {
			ra, rb := stateRank(a), stateRank(b)
			if ra != rb {
				return ra < rb
			}
			return a.LastSeen > b.LastSeen
		}
	}
	return func(a, b ledger.Session) bool { return a.LastSeen > b.LastSeen }
}

// stateRank puts what needs attention first: reboot victims, then running
// work, then parked, then history, then what the user has already put away.
func stateRank(s ledger.Session) int {
	switch {
	case s.Archived:
		return 6
	case s.DoneAt > 0:
		return 5
	}
	switch s.State {
	case "crashed":
		return 0
	case "live":
		return 1
	case "parked":
		return 2
	case "ended":
		return 3
	}
	return 4
}

// currentGroupKey is the group the cursor is in, whether it sits on the
// header or on one of its sessions. Flat view has no groups.
func (m model) currentGroupKey() string {
	if m.view == viewFlat || m.cursor < 0 || m.cursor >= len(m.rows) {
		return ""
	}
	if r := m.rows[m.cursor]; r.isHeader {
		return r.key
	}
	return m.groupOf(m.rows[m.cursor].sess)
}

func (m model) groupLabel(key string, list []row) string {
	var label string
	if f, ok := strings.CutPrefix(key, "feature:"); ok {
		label = f
		// A feature usually carries one task; name it so the header answers
		// "which ticket is this?" without opening a session.
		var tasks []string
		seen := map[string]bool{}
		for _, r := range list {
			if t := r.sess.Task; t != "" && !seen[t] {
				seen[t] = true
				tasks = append(tasks, t)
			}
		}
		if len(tasks) > 0 {
			if len(tasks) > 2 {
				tasks = append(tasks[:2], "…")
			}
			label += "  [" + strings.Join(tasks, ", ") + "]"
		}
	} else {
		label = baseName(key)
		if label == "" {
			label = key
		}
	}
	nLive := 0
	for _, r := range list {
		if r.sess.State == "live" {
			nLive++
		}
	}
	suffix := fmt.Sprintf("  (%d)", len(list))
	if nLive > 0 {
		suffix = fmt.Sprintf("  (%d, %d live)", len(list), nLive)
	}
	return label + suffix
}

// viewWidth guards against an implausibly narrow reported width (some pty
// wrappers report a stub size before the first real resize event), which would
// otherwise truncate every title to a few characters.
func (m model) viewWidth() int {
	if m.width < 60 {
		return 100
	}
	return m.width
}

func (m model) current() (ledger.Session, bool) {
	if m.cursor < 0 || m.cursor >= len(m.rows) || m.rows[m.cursor].isHeader {
		return ledger.Session{}, false
	}
	return m.rows[m.cursor].sess, true
}

func (m model) byID(id string) (ledger.Session, bool) {
	for _, s := range m.all {
		if s.SessionID == id {
			return s, true
		}
	}
	return ledger.Session{}, false
}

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

// cmdTUI runs the interactive picker.
func cmdTUI(initialFilter string) int {
	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "open ledger:", err)
		return 1
	}

	list, err := loadAll(db)
	if err != nil {
		db.Close()
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(list) == 0 {
		db.Close()
		fmt.Println("ledger is empty. run `claude-lord backfill` first.")
		return 0
	}

	m := newModel(list, initialFilter)
	m.db = db
	p := tea.NewProgram(m, tea.WithAltScreen())
	final, err := p.Run()
	// Close before any exec: the process image is about to become claude,
	// which has no business holding the ledger. A background refresh still
	// in flight just gets a closed-database error nobody reads.
	db.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tui:", err)
		return 1
	}

	fm, ok := final.(model)
	if !ok || fm.chosen == nil {
		return 0
	}
	// The program has exited and restored the terminal, so it is safe to
	// replace this process with claude.
	return execResume(*fm.chosen)
}
