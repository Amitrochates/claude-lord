package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// Everything the picker does beyond navigating: curation writes, and actions
// that reach outside the process (browser, clipboard, terminals, the user's
// task tool). The outward-facing ones go through package variables so tests
// can observe them without opening windows or touching the real clipboard.

var (
	openURLFn     = openURL
	clipboardFn   = copyToClipboard
	spawnShellFn  = spawnShell
	spawnResumeFn = spawnResume
)

// ---------------------------------------------------------------------------
// Text input and confirmation.
// ---------------------------------------------------------------------------

type inputKind int

const (
	inputRename inputKind = iota
	inputNote
	inputTaskLog
)

// textInput is a one-line inline editor. Deliberately minimal — append,
// backspace, clear — because every field it edits is a short line, and a
// cursor-addressable editor would be a dependency for no real gain.
type textInput struct {
	kind  inputKind
	label string
	text  string
	id    string // target session
	task  string // for inputTaskLog
}

type confirmation struct {
	prompt string
	ids    []string
}

func (m model) inputKey(msg tea.KeyMsg) (model, tea.Cmd) {
	in := *m.input
	switch msg.Type {
	case tea.KeyEsc:
		m.input = nil
		return m, nil
	case tea.KeyEnter:
		m.input = nil
		return m.commitInput(in)
	}
	if next, ok := editLine(in.text, msg); ok {
		in.text = next
		m.input = &in
	}
	return m, nil
}

func (m model) commitInput(in textInput) (model, tea.Cmd) {
	switch in.kind {
	case inputRename:
		s, _ := m.byID(in.id)
		text := strings.TrimSpace(in.text)
		// Accepting the prefilled AI title unchanged must not pin it as an
		// override — the AI title would then stop following the session.
		if s.UserTitle == "" && text == s.DisplayTitle() {
			return m, nil
		}
		m.write(func(db *ledger.DB) error { return db.SetUserTitle(in.id, text) },
			ifElse(text == "", "title reset", "renamed"))
	case inputNote:
		text := strings.TrimSpace(in.text)
		m.write(func(db *ledger.DB) error { return db.SetNote(in.id, text) },
			ifElse(text == "", "note cleared", "note saved"))
	case inputTaskLog:
		if strings.TrimSpace(in.text) == "" {
			return m, nil
		}
		return m, runTaskLog(m.taskLogCmd, in.task, in.text)
	}
	return m, nil
}

func (m model) confirmKey(msg tea.KeyMsg) (model, tea.Cmd) {
	c := m.confirm
	m.confirm = nil
	if msg.String() != "y" && msg.String() != "Y" {
		m.setOK("cancelled")
		return m, nil
	}
	ids := c.ids
	m.write(func(db *ledger.DB) error { return db.SetArchived(ids, true) },
		fmt.Sprintf("archived %d session%s", len(ids), plural(len(ids))))
	return m, nil
}

// ---------------------------------------------------------------------------
// Curation.
// ---------------------------------------------------------------------------

type flagKind int

const (
	flagArchive flagKind = iota
	flagDone
)

// targets is what a curation key acts on: every marked session if any are
// marked, otherwise the one under the cursor. Marks survive searches, so a
// set can be built up across several queries and acted on once.
func (m model) targets() []string {
	if len(m.marks) > 0 {
		ids := make([]string, 0, len(m.marks))
		for _, s := range m.all { // ledger order, so the result is stable
			if m.marks[s.SessionID] {
				ids = append(ids, s.SessionID)
			}
		}
		return ids
	}
	if s, ok := m.current(); ok {
		return []string{s.SessionID}
	}
	return nil
}

// toggleFlag flips done or archived on the targets. For a mixed set the
// action is "set": toggling "some archived" to "none archived" would undo
// work the user did earlier, which is the more surprising outcome.
func (m *model) toggleFlag(f flagKind) {
	ids := m.targets()
	if len(ids) == 0 {
		return
	}
	allOn := true
	for _, id := range ids {
		s, _ := m.byID(id)
		if (f == flagArchive && !s.Archived) || (f == flagDone && s.DoneAt == 0) {
			allOn = false
			break
		}
	}
	on := !allOn
	verb := map[bool]string{true: "archived", false: "unarchived"}[on]
	if f == flagDone {
		verb = map[bool]string{true: "done", false: "undone"}[on]
	}
	msg := fmt.Sprintf("%s %d session%s", verb, len(ids), plural(len(ids)))
	if len(ids) == 1 {
		s, _ := m.byID(ids[0])
		msg = verb + ": " + s.DisplayTitle()
	}
	bulk := len(m.marks) > 0
	if m.write(func(db *ledger.DB) error {
		if f == flagArchive {
			return db.SetArchived(ids, on)
		}
		return db.SetDone(ids, on)
	}, msg) && bulk {
		m.marks = map[string]bool{} // the set has been acted on
	}
}

// confirmArchiveVisible arms a confirmation for archiving every session the
// current filter and search match — including those inside collapsed groups,
// since collapsing hides rows, not sessions. `/pr:merged` then `A` is how a
// week of shipped work gets put away in one go.
func (m *model) confirmArchiveVisible() {
	var ids []string
	for _, id := range m.matchedIDs {
		if s, ok := m.byID(id); ok && !s.Archived {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		m.setOK("nothing to archive")
		return
	}
	what := "under filter " + filterName(m.filter)
	if strings.TrimSpace(m.search) != "" {
		what += " matching “" + strings.TrimSpace(m.search) + "”"
	}
	m.confirm = &confirmation{
		prompt: fmt.Sprintf("archive %d session%s %s?", len(ids), plural(len(ids)), what),
		ids:    ids,
	}
}

// write runs one ledger mutation and reloads, keeping the cursor where it was.
// Writes are synchronous: each is a single small transaction, and doing them
// inline means the screen after the keypress is already the truth.
func (m *model) write(fn func(*ledger.DB) error, okMsg string) bool {
	if m.db == nil {
		m.setErr("read-only: no ledger open")
		return false
	}
	if err := fn(m.db); err != nil {
		m.setErr(err.Error())
		return false
	}
	m.reload()
	if m.statusErr {
		return false
	}
	m.setOK(okMsg)
	return true
}

func (m *model) reload() {
	list, err := loadAll(m.db)
	if err != nil {
		m.setErr("reload: " + err.Error())
		return
	}
	m.gen++ // any refresh already in flight predates this write
	m.all = list
	m.rebuild()
}

// ---------------------------------------------------------------------------
// Outward actions.
// ---------------------------------------------------------------------------

func (m *model) openPR() {
	s, ok := m.current()
	if !ok {
		return
	}
	if s.PRUrl == "" {
		m.setErr("no PR recorded for this session")
		return
	}
	if err := openURLFn(s.PRUrl); err != nil {
		m.setErr(fmt.Sprintf("%v — %s", err, s.PRUrl))
		return
	}
	m.setOK("opened " + s.PRUrl)
}

// resumeCommand is the one-liner that resumes s from any shell. The cd is not
// optional: `claude --resume` only finds a session from its own directory.
func resumeCommand(s ledger.Session) string {
	return "cd " + shellQuote(s.Cwd) + " && claude --resume " + s.SessionID
}

// resumeCommandFor is resumeCommand from wherever restore would really resume
// s: the stand-in directory when the recorded cwd is gone (see
// resolveResumeDir), else the recorded cwd, so the command at least names it.
func resumeCommandFor(s ledger.Session) string {
	if dir, _, err := resolveResumeDir(s); err == nil {
		s.Cwd = dir
	}
	return resumeCommand(s)
}

func (m *model) copyResume() {
	s, ok := m.current()
	if !ok {
		return
	}
	// Copy the command that will actually work: from the stand-in directory
	// if the recorded one is gone.
	if rd := m.resumeDirFor(s); rd.err == "" {
		s.Cwd = rd.dir
	}
	cmd := resumeCommand(s)
	via, err := clipboardFn(cmd)
	if err != nil {
		m.setErr("copy failed: " + err.Error() + " — " + cmd)
		return
	}
	m.setOK("copied (" + via + "): " + cmd)
}

func (m *model) openShell() {
	s, ok := m.current()
	if !ok {
		return
	}
	rd := m.resumeDirFor(s)
	if rd.err != "" {
		m.setErr(rd.err)
		return
	}
	host, err := spawnShellFn(rd.dir)
	if err != nil {
		m.setErr(err.Error())
		return
	}
	m.setOK(fmt.Sprintf("opened a shell in %s (%s)", tildeHome(rd.dir), host))
}

// resumeDir is resolveResumeDir's answer, flattened for caching.
type resumeDir struct {
	dir, note, err string
}

// resumeDirFor resolves where s would resume. The common case — the cwd is
// still there — is one stat and is never cached, so a directory deleted
// while the picker is open is noticed; only the fallback search is cached.
func (m model) resumeDirFor(s ledger.Session) resumeDir {
	if st, err := os.Stat(s.Cwd); err == nil && st.IsDir() {
		return resumeDir{dir: s.Cwd}
	}
	if rd, ok := m.resumeDirs[s.SessionID]; ok {
		return rd
	}
	dir, note, err := resolveResumeDir(s)
	rd := resumeDir{dir: dir, note: note}
	if err != nil {
		rd.err = err.Error()
	}
	if m.resumeDirs != nil {
		m.resumeDirs[s.SessionID] = rd
	}
	return rd
}

// resumeInWindow is `enter`. When the cwd was substituted, the note is the
// status line, in warning colour: resuming somewhere other than where the
// work happened is exactly what the user must not miss.
func (m *model) resumeInWindow(s ledger.Session) {
	rd := m.resumeDirFor(s)
	if rd.err != "" {
		m.setErr(rd.err)
		return
	}
	host, err := spawnResumeFn(rd.dir, s)
	switch {
	case err != nil:
		m.setErr(err.Error() + "  (press r to resume in this terminal)")
	case rd.note != "":
		m.setErr(fmt.Sprintf("opened in a new %s window — %s", host, rd.note))
	default:
		m.setOK(fmt.Sprintf("opened %s in a new %s window", s.DisplayTitle(), host))
	}
}

// openURL hands a URL to the user's browser: $BROWSER if set (the
// convention many CLI tools honour), else xdg-open.
func openURL(url string) error {
	if b := os.Getenv("BROWSER"); b != "" {
		if p, err := lookPath(b); err == nil {
			return start(p, []string{url}, "")
		}
	}
	if p, err := lookPath("xdg-open"); err == nil {
		return start(p, []string{url}, "")
	}
	return fmt.Errorf("no browser found (set $BROWSER)")
}

// copyToClipboard tries the native clipboard tools for the session type, then
// falls back to OSC 52 — an escape sequence the terminal itself turns into a
// clipboard write, which is the only route that works over SSH. It reports
// which route it took.
func copyToClipboard(text string) (string, error) {
	type tool struct {
		bin  string
		args []string
		env  string // display variable the tool needs
	}
	for _, t := range []tool{
		{"wl-copy", nil, "WAYLAND_DISPLAY"},
		{"xclip", []string{"-selection", "clipboard"}, "DISPLAY"},
		{"xsel", []string{"--clipboard", "--input"}, "DISPLAY"},
	} {
		if os.Getenv(t.env) == "" {
			continue
		}
		p, err := lookPath(t.bin)
		if err != nil {
			continue
		}
		cmd := exec.Command(p, t.args...)
		cmd.Stdin = strings.NewReader(text)
		// xclip and wl-copy fork a daemon that holds the selection; don't
		// wait on it past the point it has read its input.
		cmd.WaitDelay = time.Second
		if err := cmd.Run(); err == nil {
			return t.bin, nil
		}
	}
	// Written straight to the terminal: the sequence is invisible, so it
	// cannot disturb the frame the renderer is drawing.
	fmt.Fprint(os.Stdout, osc52(text))
	return "OSC 52", nil
}

func osc52(text string) string {
	seq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\a"
	if os.Getenv("TMUX") != "" {
		// tmux swallows OSC 52 unless wrapped in its passthrough envelope.
		seq = "\x1bPtmux;" + strings.ReplaceAll(seq, "\x1b", "\x1b\x1b") + "\x1b\\"
	}
	return seq
}

// ---------------------------------------------------------------------------
// Task summary.
//
// Deliberately generic: the picker knows only that a session may carry a task
// id, and that the user may have a command which says something about one.
// CLAUDE_LORD_TASK_CMD is a shell template with {task}; its first lines of
// stdout go in the detail pane. CLAUDE_LORD_TASK_LOG_CMD adds {msg}, for `L`.
// ---------------------------------------------------------------------------

const (
	taskTimeout    = 2 * time.Second
	taskMaxLines   = 6
	taskLogTimeout = 5 * time.Second
)

type taskSummary struct {
	pending bool
	lines   []string
	err     string
}

type taskMsg struct {
	task  string
	lines []string
	err   string
}

type taskLogMsg struct {
	task string
	err  error
}

// fetchTaskIfNeeded starts a summary fetch for the selected session's task,
// once per task id for the picker's lifetime (or until `L` invalidates it).
// It records the fetch as pending before returning, so the next Update does
// not start a second one.
func (m model) fetchTaskIfNeeded() tea.Cmd {
	if m.taskCmd == "" || m.tasks == nil {
		return nil
	}
	s, ok := m.current()
	if !ok || s.Task == "" {
		return nil
	}
	if _, seen := m.tasks[s.Task]; seen {
		return nil
	}
	m.tasks[s.Task] = &taskSummary{pending: true}
	tmpl, task := m.taskCmd, s.Task
	return func() tea.Msg {
		out, err := runTemplate(tmpl, map[string]string{"task": task}, taskTimeout)
		if err != nil {
			return taskMsg{task: task, err: err.Error()}
		}
		return taskMsg{task: task, lines: firstLines(out, taskMaxLines)}
	}
}

func (m *model) startTaskLog() {
	s, ok := m.current()
	switch {
	case !ok:
		return
	case m.taskLogCmd == "":
		m.setErr("set CLAUDE_LORD_TASK_LOG_CMD to log to tasks")
	case s.Task == "":
		m.setErr("this session has no task")
	default:
		m.input = &textInput{kind: inputTaskLog, label: "log to " + s.Task, id: s.SessionID, task: s.Task}
	}
}

func runTaskLog(tmpl, task, msg string) tea.Cmd {
	return func() tea.Msg {
		_, err := runTemplate(tmpl, map[string]string{"task": task, "msg": msg}, taskLogTimeout)
		return taskLogMsg{task: task, err: err}
	}
}

// expandTemplate turns {name} placeholders into references to environment
// variables carrying the values, and returns those variables.
//
// The values never become shell source, so no task id or log line — quotes,
// `$(...)`, backticks and all — can execute, whatever quoting surrounds the
// placeholder. Splicing in single-quoted values instead was safe only for a
// bare {msg}: the natural "{msg}" put them inside double quotes, where the
// single quotes are literal and command substitution runs. A placeholder the
// user already quoted has those quotes absorbed; one inside a longer
// double-quoted string still works, because "a "$X" b" is one word.
func expandTemplate(tmpl string, vars map[string]string) (string, []string) {
	pairs := make([]string, 0, 6*len(vars))
	env := make([]string, 0, len(vars))
	for k, v := range vars {
		name := "CLAUDE_LORD_" + strings.ToUpper(k)
		ref := `"$` + name + `"`
		// Quoted forms first: at each position the replacer tries its pairs
		// in argument order.
		pairs = append(pairs, `'{`+k+`}'`, ref, `"{`+k+`}"`, ref, "{"+k+"}", ref)
		env = append(env, name+"="+v)
	}
	return strings.NewReplacer(pairs...).Replace(tmpl), env
}

func runTemplate(tmpl string, vars map[string]string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	script, env := expandTemplate(tmpl, vars)
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// A grandchild holding stdout open would otherwise keep Wait blocked
	// long after the timeout killed sh.
	cmd.WaitDelay = 500 * time.Millisecond
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("timed out after %s", timeout)
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("%w: %s", err, firstLine(msg))
		}
		return "", err
	}
	return stdout.String(), nil
}

func firstLines(s string, n int) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		if len(out) == n {
			break
		}
		out = append(out, strings.TrimRight(l, " \t\r"))
	}
	if len(out) == 1 && out[0] == "" {
		return nil
	}
	return out
}

// ---------------------------------------------------------------------------

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func ifElse(c bool, a, b string) string {
	if c {
		return a
	}
	return b
}
