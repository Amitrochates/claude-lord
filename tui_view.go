package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// searchHint is shown under the search prompt. The token language is only
// discoverable if it is on screen at the moment it can be used.
const searchHint = `repo: branch: feature: task: id:  state:live|crashed|parked|ended|done|archived  ` +
	`pr:open|merged|draft|closed|none  age:<3d  is:worktree|missing|noted  -negate  "a phrase"`

func (m model) View() string {
	if m.showHelp {
		return m.helpView()
	}
	detail, footer, listHeight := m.layout()

	var b strings.Builder
	b.WriteString(m.headerLine())
	b.WriteString("\n\n")

	start := 0
	if m.cursor >= listHeight {
		start = m.cursor - listHeight + 1
	}
	end := min(len(m.rows), start+listHeight)
	for i := start; i < end; i++ {
		b.WriteString(m.renderRow(m.rows[i], i == m.cursor))
		b.WriteString("\n")
	}

	b.WriteString("\n")
	b.WriteString(detail)
	b.WriteString("\n")
	b.WriteString(footer)
	return b.String()
}

// layout renders the detail pane and footer first, so the list gets exactly
// the lines they leave over — a detail pane that grows (notes, a task summary)
// must shrink the list, not push the footer off screen.
func (m model) layout() (detail, footer string, listHeight int) {
	detail = m.detail()
	footer = m.footer()
	used := 2 + 1 + lineCount(detail) + 1 + lineCount(footer) // header+gap, gaps
	return detail, footer, max(5, m.height-used)
}

func (m model) listHeight() int {
	_, _, h := m.layout()
	return h
}

func lineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}

func (m model) headerLine() string {
	title := "claude-lord  ·  " + filterName(m.filter)
	meta := fmt.Sprintf("   %d sessions  ·  sort: %s  ·  view: %s",
		m.matched, sortNames[m.sort], viewNames[m.view])
	out := styHeader.Render(title) + styDim.Render(meta)
	if n := len(m.marks); n > 0 {
		out += styMark.Render(fmt.Sprintf("  ·  %d marked", n))
	}
	return out
}

func (m model) renderRow(r row, selected bool) string {
	if r.isHeader {
		// Headers are navigable (enter/space toggles the group), so they must
		// show the cursor too — otherwise moving onto one looks like the
		// selection vanished.
		if selected {
			return "  " + stySelected.Render(" "+r.label+" ")
		}
		return "  " + styRepo.Render(r.label)
	}
	s := r.sess
	label := stateLabel(s)
	badge := stateStyle(label).Render(fmt.Sprintf("%-8s", label))

	// Worktrees group under their parent repo, so name the worktree on the
	// row itself — otherwise sibling worktrees look like identical entries.
	// Flat view has no group headers at all, so the repo goes on the row too.
	name := s.DisplayTitle()
	if s.IsWorktree {
		name = baseName(s.WorktreeRoot) + " · " + name
	}
	if m.view == viewFlat {
		name = baseName(groupKey(s)) + " · " + name
	}
	// The PR badge rides inside the name column rather than in a column of
	// its own: most sessions have no PR, and a reserved column would waste
	// four cells on every one of them. Inside the name it is padded with the
	// name, so the message column still lines up.
	pr := prBadge(s)
	if pr != "" {
		name = pr + " " + name
	}
	msg := s.LastMsg
	if r.snippet != "" {
		// The prompt that matched replaces the last message: it is the reason
		// the row is here, and the last message may say nothing about it.
		msg = "» " + r.snippet
	}
	name, msg = m.nameAndMessage(name, msg)
	if pr != "" && strings.HasPrefix(name, pr) {
		name = prStyle(s).Render(pr) + name[len(pr):]
	}

	line := fmt.Sprintf("%s %-5s %s", badge, age(s.LastSeen), name)
	if msg != "" {
		// Dimmed, so the eye still lands on the title first and the message
		// reads as the subordinate detail it is.
		line += "  " + styDim.Render(msg)
	}

	// The mark sits in the cell just before the row text. On the selected row
	// that cell is the highlight's left padding, so the mark and the text keep
	// the same columns whether or not the row is selected.
	mark := " "
	if m.marks[s.SessionID] {
		mark = "•"
	}
	if selected {
		return "  ▸ " + stySelected.Render(mark+stripStyle(line)+" ")
	}
	if mark != " " {
		mark = styMark.Render(mark)
	}
	return "    " + mark + line
}

// stateLabel is what the state column shows. The user's own verdict outranks
// the lifecycle: a crashed session marked done no longer needs restoring, so
// "crashed" in red would be a false alarm.
func stateLabel(s ledger.Session) string {
	switch {
	case s.Archived:
		return "archived"
	case s.DoneAt > 0:
		return "done"
	}
	return s.State
}

// prBadge is the PR's state at a glance. A PR not yet checked against GitHub
// still gets a badge — the link exists, only its state is unknown.
func prBadge(s ledger.Session) string {
	if s.PRUrl == "" {
		return ""
	}
	switch strings.ToUpper(s.PRState) {
	case "MERGED":
		return "PR✓"
	case "CLOSED":
		return "PR✗"
	case "OPEN":
		if s.PRDraft {
			return "PR◐"
		}
		return "PR●"
	}
	return "PR·"
}

func prStyle(s ledger.Session) lipgloss.Style {
	switch strings.ToUpper(s.PRState) {
	case "MERGED":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("13")) // GitHub's merged purple
	case "CLOSED":
		return styWarn
	case "OPEN":
		if s.PRDraft {
			return styDim
		}
		return styOK
	}
	return styDim
}

func prDescription(s ledger.Session) string {
	var parts []string
	switch st := strings.ToLower(s.PRState); {
	case st == "":
		parts = append(parts, "not checked")
	case st == "open" && s.PRDraft:
		parts = append(parts, "draft")
	default:
		parts = append(parts, st)
	}
	switch strings.ToUpper(s.PRReview) {
	case "APPROVED":
		parts = append(parts, "approved")
	case "CHANGES_REQUESTED":
		parts = append(parts, "changes requested")
	case "REVIEW_REQUIRED":
		parts = append(parts, "review required")
	}
	return strings.Join(parts, " · ")
}

func absTime(ms int64) string {
	if ms == 0 {
		return "?"
	}
	return time.UnixMilli(ms).Format("2006-01-02 15:04")
}

// detail renders the selected session's context — the "what was I doing here?"
// answer, without needing to resume. It is capped to half the screen so a
// long note or task summary cannot squeeze the list to nothing.
func (m model) detail() string {
	s, ok := m.current()
	if !ok {
		return styDim.Render("  (no session selected)")
	}
	w := m.viewWidth()
	var lines []string
	add := func(l string) { lines = append(lines, "  "+l) }

	loc := styDim.Render(tildeHome(s.Cwd))
	if s.Branch != "" && s.Branch != "HEAD" {
		loc += "  " + styDim.Render("["+s.Branch+"]")
	}
	if _, err := os.Stat(s.Cwd); err != nil {
		// resumeDirs is filled by Update, so
		// rendering never does the fallback search itself.
		if rd, ok := m.resumeDirs[s.SessionID]; ok && rd.err == "" {
			loc += "  " + styWarn.Render("(cwd missing — resumes in "+tildeHome(rd.dir)+")")
		} else {
			loc += "  " + styWarn.Render("(cwd missing — cannot resume)")
		}
	}
	add(loc)
	add(styDim.Render(fmt.Sprintf("%s  ·  first %s  ·  last %s  ·  %s",
		s.SessionID, absTime(s.FirstSeen), absTime(s.LastSeen), s.State)))

	var tags []string
	if s.Feature != "" {
		tags = append(tags, "feature "+s.Feature)
	}
	if s.Task != "" {
		tags = append(tags, "task "+s.Task)
	}
	if len(tags) > 0 {
		add(styRepo.Render(strings.Join(tags, "  ·  ")))
	}
	var flags []string
	if s.DoneAt > 0 {
		flags = append(flags, stateStyle("done").Render("✓ done "+absTime(s.DoneAt)))
	}
	if s.Archived {
		flags = append(flags, styDim.Render("archived"))
	}
	if len(flags) > 0 {
		add(strings.Join(flags, "  ·  "))
	}
	if s.PRUrl != "" {
		add(prStyle(s).Render(prBadge(s)+" "+prDescription(s)) + "  " + styDim.Render(s.PRUrl))
	}
	if s.Notes != "" {
		for i, l := range wrap(s.Notes, w-10, 2) {
			prefix := "      "
			if i == 0 {
				prefix = "note  "
			}
			add(styNote.Render(prefix + l))
		}
	}
	if s.Goal != "" {
		lines = append(lines, "")
		for _, l := range wrap(s.Goal, w-6, 3) {
			add(styGoal.Render(l))
		}
	}
	// The row truncates the message to one column; here there is room for
	// more of it, which is often the only record of what was actually asked.
	if s.LastMsg != "" {
		lines = append(lines, "")
		for _, l := range wrap(s.LastMsg, w-8, 2) {
			add(styDim.Render("› ") + styGoal.Render(l))
		}
	}
	if r := m.rows[m.cursor]; r.snippet != "" {
		label := "prompt match"
		if r.hits > 1 {
			label = fmt.Sprintf("prompt match (%d)", r.hits)
		}
		add(styMark.Render(label+"  ") + styGoal.Render(truncate(r.snippet, w-8-len(label))))
	}
	if s.Task != "" && m.taskCmd != "" {
		lines = append(lines, "")
		lines = append(lines, m.taskLines(s.Task, w)...)
	}

	if limit := max(6, m.height/2); len(lines) > limit {
		lines = lines[:limit]
	}
	return strings.Join(lines, "\n") + "\n"
}

func (m model) taskLines(task string, w int) []string {
	head := "  " + styRepo.Render("task "+task)
	ts := m.tasks[task]
	switch {
	case ts == nil || ts.pending:
		return []string{head + styDim.Render("  loading…")}
	case ts.err != "":
		return []string{head + "  " + styWarn.Render(truncate(ts.err, w-20))}
	case len(ts.lines) == 0:
		return []string{head + styDim.Render("  (no output)")}
	}
	out := []string{head}
	for _, l := range ts.lines {
		out = append(out, "    "+styGoal.Render(truncate(l, w-6)))
	}
	return out
}

func (m model) footer() string {
	var b strings.Builder
	w := m.viewWidth()
	switch {
	case m.confirm != nil:
		b.WriteString(styWarn.Render(m.confirm.prompt + "  y/n"))
	case m.input != nil:
		b.WriteString(styHeader.Render(m.input.label+" › ") + m.input.text + "█")
		b.WriteString("\n" + styFooter.Render("enter save · esc cancel · ctrl+u clear"))
	case m.inSearch:
		b.WriteString(styHeader.Render("/" + m.search + "█"))
		b.WriteString("\n" + styFooter.Render(truncate(searchHint, w-2)))
	default:
		help := "enter window · r here · / search · tab filter · s sort · v view · m mark · a archive · d done · R rename · n note · ? help · q quit"
		if m.search != "" {
			help = "search: " + m.search + "  ·  esc clear · " + help
		}
		b.WriteString(styFooter.Render(truncate(help, w-2)))
	}
	if m.status != "" {
		sty := styOK
		if m.statusErr {
			sty = styWarn
		}
		b.WriteString("\n" + sty.Render(truncate(m.status, w-2)))
	}
	return b.String()
}

var helpKeys = [][2]string{
	{"", "move"},
	{"j/k ↑/↓", "move"},
	{"g/G", "top / bottom"},
	{"pgup/pgdn", "half a page"},
	{"space h/l", "collapse / expand the group"},
	{"z", "collapse every group"},
	{"", "find"},
	{"/", "search: free text (also prompt history) and key:value tokens"},
	{"tab", "cycle filter: active · crashed · live · parked · ended · done · archived"},
	{"s", "cycle sort: last active · first seen · title · state"},
	{"v", "cycle grouping: repo · feature · flat"},
	{"esc", "clear marks, then search, then quit"},
	{"", "resume"},
	{"enter", "resume in a new window (on a header: toggle it)"},
	{"r", "resume in this terminal (quits the picker)"},
	{"c", "open a shell in the session's directory, in a new window"},
	{"y", "copy the resume command"},
	{"o", "open the PR in a browser"},
	{"", "curate"},
	{"R", "rename (empty restores the AI title)"},
	{"n", "edit the note"},
	{"m", "mark / unmark (a and d then act on every marked session)"},
	{"d", "toggle done"},
	{"a", "toggle archived"},
	{"A", "archive every session matching the current filter and search"},
	{"L", "append a line to the session's task log ($CLAUDE_LORD_TASK_LOG_CMD)"},
	{"", ""},
	{"?", "this help · q quit"},
}

func (m model) helpView() string {
	var b strings.Builder
	b.WriteString(styHeader.Render("claude-lord  ·  keys") + "\n")
	for _, kv := range helpKeys {
		if kv[0] == "" {
			b.WriteString("\n")
			if kv[1] != "" {
				b.WriteString("  " + styRepo.Render(kv[1]) + "\n")
			}
			continue
		}
		b.WriteString(fmt.Sprintf("    %-11s %s\n", kv[0], kv[1]))
	}
	b.WriteString("\n  " + styRepo.Render("search tokens") + "\n")
	for _, l := range wrap(searchHint, m.viewWidth()-6, 4) {
		b.WriteString("    " + styDim.Render(l) + "\n")
	}
	b.WriteString("\n" + styFooter.Render("  any key to close"))
	return b.String()
}

func wrap(s string, width, maxLines int) []string {
	s = strings.Join(strings.Fields(s), " ")
	if width < 20 {
		width = 20
	}
	var out []string
	for len(s) > 0 && len(out) < maxLines {
		if lipgloss.Width(s) <= width {
			out = append(out, s)
			break
		}
		// Cut on a rune boundary within width columns, then back off to the
		// last space so words stay whole.
		cut, w := 0, 0
		for i, r := range s {
			rw := lipgloss.Width(string(r))
			if w+rw > width {
				cut = i
				break
			}
			w += rw
		}
		if sp := strings.LastIndex(s[:cut], " "); sp > 0 {
			cut = sp
		}
		if cut <= 0 {
			cut = len(s)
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
