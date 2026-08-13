package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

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
)

func stateStyle(state string) lipgloss.Style {
	switch state {
	case "live":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("10")) // green
	case "crashed":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("9")) // red
	case "parked":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("11")) // yellow
	default:
		return styDim
	}
}

// row is either a repo header or a session.
type row struct {
	isHeader bool
	label    string
	key      string // repo key, for headers
	sess     ledger.Session
}

type model struct {
	all       []ledger.Session
	rows      []row
	cursor    int
	filter    string // "" | live | crashed | parked
	search    string
	inSearch  bool
	width     int
	height    int
	chosen    *ledger.Session
	status    string
	statusErr bool
	collapsed map[string]bool // repo key -> collapsed
	// matched counts sessions passing the current filter/search, independent of
	// whether their group is collapsed — collapsing hides rows, not sessions.
	matched int
}

var filterCycle = []string{"", "crashed", "live", "parked"}

func newModel(sessions []ledger.Session, initialFilter string) model {
	m := model{
		all: sessions, filter: initialFilter,
		width: 120, height: 34,
		collapsed: map[string]bool{},
	}
	// Collapse repos with nothing live or crashed. A long-lived install
	// accumulates hundreds of sessions, and a single busy repo can hold dozens,
	// so an always-expanded list is unusable. What needs attention stays open;
	// history stays one keypress away.
	byRepo := map[string][]ledger.Session{}
	for _, s := range sessions {
		byRepo[groupKey(s)] = append(byRepo[groupKey(s)], s)
	}
	for key, list := range byRepo {
		interesting := false
		for _, s := range list {
			if s.State == "live" || s.State == "crashed" {
				interesting = true
				break
			}
		}
		m.collapsed[key] = !interesting
	}
	m.rebuild()
	// Open on the first actual session so the detail pane has something to show.
	for i, r := range m.rows {
		if !r.isHeader {
			m.cursor = i
			break
		}
	}
	return m
}

func groupKey(s ledger.Session) string {
	if s.RepoRoot != "" {
		return s.RepoRoot
	}
	return s.Cwd // non-git dirs group under their own path
}

// rebuild groups sessions under their repo and flattens to display rows.
//
// Grouping matters more than it looks: a repo can accumulate dozens of
// worktrees, so a flat list is unreadable. Repo -> worktree is the hierarchy
// that matches how the work is actually organised.
func (m *model) rebuild() {
	groups := map[string][]ledger.Session{}
	var order []string
	m.matched = 0

	for _, s := range m.all {
		if m.filter != "" && s.State != m.filter {
			continue
		}
		if m.search != "" && !matches(s, m.search) {
			continue
		}
		m.matched++
		key := groupKey(s)
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], s)
	}

	// Repos sorted by their most recent activity, so what you touched last is
	// at the top.
	sort.SliceStable(order, func(i, j int) bool {
		return newest(groups[order[i]]) > newest(groups[order[j]])
	})

	m.rows = nil
	for _, key := range order {
		list := groups[key]
		sort.SliceStable(list, func(i, j int) bool { return list[i].LastSeen > list[j].LastSeen })

		// A search should reveal what it matched, not hide it behind a
		// collapsed header.
		collapsed := m.collapsed[key] && m.search == ""
		marker := "▾ "
		if collapsed {
			marker = "▸ "
		}
		m.rows = append(m.rows, row{isHeader: true, key: key, label: marker + repoLabel(key, list)})
		if collapsed {
			continue
		}
		for _, s := range list {
			m.rows = append(m.rows, row{sess: s})
		}
	}
	if m.cursor >= len(m.rows) {
		m.cursor = max(0, len(m.rows)-1)
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
}

// currentGroupKey is the repo group the cursor is in, whether it sits on the
// header or on one of its sessions.
func (m model) currentGroupKey() string {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return ""
	}
	if r := m.rows[m.cursor]; r.isHeader {
		return r.key
	}
	return groupKey(m.rows[m.cursor].sess)
}

func newest(list []ledger.Session) int64 {
	var n int64
	for _, s := range list {
		if s.LastSeen > n {
			n = s.LastSeen
		}
	}
	return n
}

func repoLabel(key string, list []ledger.Session) string {
	label := baseName(key)
	if label == "" {
		label = key
	}
	nLive := 0
	for _, s := range list {
		if s.State == "live" {
			nLive++
		}
	}
	suffix := fmt.Sprintf("  (%d)", len(list))
	if nLive > 0 {
		suffix = fmt.Sprintf("  (%d, %d live)", len(list), nLive)
	}
	return label + suffix
}

func matches(s ledger.Session, q string) bool {
	q = strings.ToLower(q)
	for _, f := range []string{s.DisplayTitle(), s.Goal, s.LastMsg, s.Branch, s.Cwd, s.Notes, s.SessionID} {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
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

func (m model) Init() tea.Cmd { return nil }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tea.KeyMsg:
		if m.inSearch {
			switch msg.Type {
			case tea.KeyEnter, tea.KeyEsc:
				m.inSearch = false
				if msg.Type == tea.KeyEsc {
					m.search = ""
					m.rebuild()
				}
			case tea.KeyBackspace:
				if m.search != "" {
					m.search = m.search[:len(m.search)-1]
					m.rebuild()
				}
			case tea.KeyRunes, tea.KeySpace:
				m.search += string(msg.Runes)
				if msg.Type == tea.KeySpace {
					m.search += " "
				}
				m.rebuild()
			}
			return m, nil
		}

		switch msg.String() {
		case "q", "ctrl+c", "esc":
			return m, tea.Quit
		case "j", "down":
			if m.cursor < len(m.rows)-1 {
				m.cursor++
			}
		case "k", "up":
			if m.cursor > 0 {
				m.cursor--
			}
		case "g":
			m.cursor = 0
		case "G":
			m.cursor = len(m.rows) - 1
		case "tab":
			for i, f := range filterCycle {
				if f == m.filter {
					m.filter = filterCycle[(i+1)%len(filterCycle)]
					break
				}
			}
			m.cursor = 0
			m.rebuild()
		case "/":
			m.inSearch = true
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
			m.cursor = 0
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
				if host, err := spawnResume(s); err != nil {
					m.status, m.statusErr = err.Error()+"  (press r to resume in this terminal)", true
				} else {
					m.status, m.statusErr = fmt.Sprintf("opened %s in a new %s window", s.DisplayTitle(), host), false
				}
			}
		case "r":
			// Escape hatch for when no window can be opened (bare tty, ssh
			// without tmux) — the old behaviour: hand this terminal over.
			if s, ok := m.current(); ok {
				m.chosen = &s
				return m, tea.Quit
			}
		}
	}
	return m, nil
}

func (m model) current() (ledger.Session, bool) {
	if m.cursor < 0 || m.cursor >= len(m.rows) || m.rows[m.cursor].isHeader {
		return ledger.Session{}, false
	}
	return m.rows[m.cursor].sess, true
}

func (m model) View() string {
	var b strings.Builder

	title := "claude-lord"
	if m.filter != "" {
		title += "  ·  " + m.filter
	}
	b.WriteString(styHeader.Render(title))
	b.WriteString(styDim.Render(fmt.Sprintf("   %d sessions", m.matched)))
	b.WriteString("\n\n")

	// Reserve space for header, detail pane, and footer.
	listHeight := m.height - 12
	if listHeight < 5 {
		listHeight = 5
	}
	start := 0
	if m.cursor >= listHeight {
		start = m.cursor - listHeight + 1
	}
	end := min(len(m.rows), start+listHeight)

	for i := start; i < end; i++ {
		r := m.rows[i]
		if r.isHeader {
			// Headers are navigable (enter/space toggles the group), so they
			// must show the cursor too — otherwise moving onto one looks like
			// the selection vanished.
			if i == m.cursor {
				b.WriteString("  " + stySelected.Render(" "+r.label+" ") + "\n")
			} else {
				b.WriteString("  " + styRepo.Render(r.label) + "\n")
			}
			continue
		}
		s := r.sess
		badge := stateStyle(s.State).Render(fmt.Sprintf("%-8s", s.State))
		// Worktrees group under their parent repo, so name the worktree on the
		// row itself — otherwise sibling worktrees look like identical entries.
		name := s.DisplayTitle()
		if s.IsWorktree {
			name = baseName(s.WorktreeRoot) + " · " + name
		}
		name, msg := m.nameAndMessage(name, s.LastMsg)

		line := fmt.Sprintf("%s %-5s %s", badge, age(s.LastSeen), name)
		if msg != "" {
			// Dimmed, so the eye still lands on the title first and the message
			// reads as the subordinate detail it is.
			line += "  " + styDim.Render(msg)
		}

		if i == m.cursor {
			b.WriteString("  ▸ " + stySelected.Render(" "+stripStyle(line)+" ") + "\n")
		} else {
			// Five spaces, not four: the selected row spends one on the padding
			// inside its highlight, and the columns must line up across both
			// forms or the message column bends around the cursor.
			b.WriteString("     " + line + "\n")
		}
	}

	b.WriteString("\n")
	b.WriteString(m.detail())
	b.WriteString("\n")

	if m.inSearch {
		b.WriteString(styHeader.Render("/" + m.search + "█"))
	} else {
		help := "enter new window · r resume here · tab filter · / search · j/k move · q quit"
		if m.search != "" {
			help = "search: " + m.search + "  ·  esc clear · " + help
		}
		b.WriteString(styFooter.Render(help))
	}
	if m.status != "" {
		sty := styOK
		if m.statusErr {
			sty = styWarn
		}
		b.WriteString("\n" + sty.Render(m.status))
	}
	return b.String()
}

// detail renders the selected session's context — the "what was I doing here?"
// answer, without needing to resume.
func (m model) detail() string {
	s, ok := m.current()
	if !ok {
		return styDim.Render("  (no session selected)")
	}
	var b strings.Builder
	loc := tildeHome(s.Cwd)
	b.WriteString("  " + styDim.Render(loc))
	if s.Branch != "" && s.Branch != "HEAD" {
		b.WriteString("  " + styDim.Render("["+s.Branch+"]"))
	}
	if _, err := os.Stat(s.Cwd); err != nil {
		b.WriteString("  " + styWarn.Render("(cwd missing — cannot resume)"))
	}
	b.WriteString("\n")
	if s.PRUrl != "" {
		b.WriteString("  " + styDim.Render(s.PRUrl) + "\n")
	}
	if s.Goal != "" {
		b.WriteString("\n")
		for _, l := range wrap(s.Goal, m.width-6, 4) {
			b.WriteString("  " + styGoal.Render(l) + "\n")
		}
	}
	// The row truncates the message to one column; here there is room for the
	// whole thing, which is often the only record of what was actually asked.
	if s.LastMsg != "" {
		b.WriteString("\n")
		for _, l := range wrap(s.LastMsg, m.width-8, 3) {
			b.WriteString("  " + styDim.Render("› ") + styGoal.Render(l) + "\n")
		}
	}
	return b.String()
}

func wrap(s string, width, maxLines int) []string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if width < 20 {
		width = 20
	}
	var out []string
	for len(s) > 0 && len(out) < maxLines {
		if len(s) <= width {
			out = append(out, s)
			break
		}
		cut := strings.LastIndex(s[:width], " ")
		if cut <= 0 {
			cut = width
		}
		out = append(out, s[:cut])
		s = strings.TrimSpace(s[cut:])
	}
	return out
}

// nameAndMessage splits the row's usable width between the session title and
// the last thing the user typed.
//
// The title is padded to a fixed column so the messages line up down the list:
// a ragged left edge on the second column costs far more scanning effort than
// the wasted space saves. Titles are short and messages are long, so the split
// is deliberately lopsided in the message's favour.
func (m model) nameAndMessage(name, msg string) (string, string) {
	avail := m.viewWidth() - 26 // gutter + state badge + age + right margin
	msg = strings.Join(strings.Fields(msg), " ")
	if msg == "" {
		return truncate(name, avail), ""
	}

	nameCol := min(max(avail*2/5, 18), 44)
	msgCol := avail - nameCol - 2
	if msgCol < 12 {
		// Too narrow to say anything useful; give the title the whole row
		// rather than show two useless fragments.
		return truncate(name, avail), ""
	}
	return padTo(truncate(name, nameCol), nameCol), truncate(msg, msgCol)
}

// Widths are measured with lipgloss.Width rather than len: a message is
// arbitrary user text, and byte-slicing it mangles multi-byte characters and
// misaligns every row that contains one.
func truncate(s string, n int) string {
	if n < 10 {
		n = 10
	}
	if lipgloss.Width(s) <= n {
		return s
	}
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if w+rw > n-1 {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	return b.String() + "…"
}

func padTo(s string, n int) string {
	if pad := n - lipgloss.Width(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

// stripStyle removes ANSI sequences so a selected row can be re-styled cleanly.
func stripStyle(s string) string {
	var b strings.Builder
	inEsc := false
	for _, r := range s {
		switch {
		case r == '\x1b':
			inEsc = true
		case inEsc && r == 'm':
			inEsc = false
		case !inEsc:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cmdTUI runs the interactive picker.
func cmdTUI(initialFilter string) int {
	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "open ledger:", err)
		return 1
	}

	list, err := db.List("", 500)
	if err != nil {
		db.Close()
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	db.Close() // release before handing the terminal over

	if len(list) == 0 {
		fmt.Println("ledger is empty. run `claude-lord backfill` first.")
		return 0
	}

	p := tea.NewProgram(newModel(list, initialFilter), tea.WithAltScreen())
	final, err := p.Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tui:", err)
		return 1
	}

	m, ok := final.(model)
	if !ok || m.chosen == nil {
		return 0
	}
	// The program has exited and restored the terminal, so it is safe to
	// replace this process with claude.
	return execResume(*m.chosen)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
