package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Amitrochates/claude-lord/internal/ledger"
	"github.com/Amitrochates/claude-lord/internal/query"
)

// Read-only commands over the ledger: list, search, show. Each has a run*
// form taking the database and writers, so tests drive them against a
// temporary ledger and inspect the output.

// withDB opens the ledger for a CLI command and closes it after.
func withDB(fn func(db *ledger.DB) int) int {
	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "open ledger:", err)
		return 1
	}
	defer db.Close()
	return fn(db)
}

// cliArgs is the flag set every command here shares. Hand-parsed rather than
// via package flag because the query is free-form and may itself start with
// '-' (a negated token), which flag would reject as an unknown option.
type cliArgs struct {
	json  bool
	all   bool
	limit int // -1 = not given
	rest  []string
}

func parseCLIArgs(args []string) (cliArgs, error) {
	c := cliArgs{limit: -1}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--json":
			c.json = true
		case a == "--all":
			c.all = true
		case a == "--limit" || strings.HasPrefix(a, "--limit="):
			v, ok := strings.CutPrefix(a, "--limit=")
			if !ok {
				if i+1 >= len(args) {
					return c, fmt.Errorf("--limit needs a number")
				}
				i++
				v = args[i]
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return c, fmt.Errorf("--limit: not a count: %q", v)
			}
			c.limit = n
		case a == "--":
			c.rest = append(c.rest, args[i+1:]...)
			return c, nil
		case strings.HasPrefix(a, "--"):
			return c, fmt.Errorf("unknown flag: %s", a)
		default:
			// Single-dash words are query negations (-alpha), not flags.
			c.rest = append(c.rest, a)
		}
	}
	return c, nil
}

// sessionJSON is the machine-readable shape of a session: every ledger field
// under a stable snake_case name, plus what a script would otherwise have to
// recompute. Timestamps stay unix milliseconds, as the ledger stores them.
type sessionJSON struct {
	SessionID     string `json:"session_id"`
	Cwd           string `json:"cwd"`
	RepoRoot      string `json:"repo_root"`
	WorktreeRoot  string `json:"worktree_root"`
	IsWorktree    bool   `json:"is_worktree"`
	Branch        string `json:"branch"`
	Title         string `json:"title"`
	UserTitle     string `json:"user_title"`
	Goal          string `json:"goal"`
	LastMsg       string `json:"last_msg"`
	LastMsgAt     int64  `json:"last_msg_at"`
	PRUrl         string `json:"pr_url"`
	SessionName   string `json:"session_name"`
	State         string `json:"state"`
	Status        string `json:"status"`
	PID           int    `json:"pid"`
	ProcStart     string `json:"proc_start"`
	LastBootAlive string `json:"last_boot_alive"`
	FirstSeen     int64  `json:"first_seen"`
	LastSeen      int64  `json:"last_seen"`
	EndedAt       int64  `json:"ended_at"`
	EndReason     string `json:"end_reason"`
	Origin        string `json:"origin"`
	Notes         string `json:"notes"`
	PRState       string `json:"pr_state"`
	PRReview      string `json:"pr_review"`
	PRDraft       bool   `json:"pr_draft"`
	PRCheckedAt   int64  `json:"pr_checked_at"`
	Feature       string `json:"feature"`
	Task          string `json:"task"`
	DoneAt        int64  `json:"done_at"`
	Archived      bool   `json:"archived"`

	DisplayTitle string         `json:"display_title"`
	ResumeCmd    string         `json:"resume_cmd"`
	AgeSeconds   int64          `json:"age_seconds"`
	PromptHit    *promptHitJSON `json:"prompt_hit,omitempty"`
}

type promptHitJSON struct {
	Count   int    `json:"count"`
	Snippet string `json:"snippet"`
	TS      int64  `json:"ts"`
}

func toJSON(s ledger.Session, now time.Time, hit *ledger.PromptHit) sessionJSON {
	j := sessionJSON{
		SessionID: s.SessionID, Cwd: s.Cwd, RepoRoot: s.RepoRoot, WorktreeRoot: s.WorktreeRoot,
		IsWorktree: s.IsWorktree, Branch: s.Branch, Title: s.Title, UserTitle: s.UserTitle,
		Goal: s.Goal, LastMsg: s.LastMsg, LastMsgAt: s.LastMsgAt, PRUrl: s.PRUrl,
		SessionName: s.SessionName, State: s.State, Status: s.Status, PID: s.PID,
		ProcStart: s.ProcStart, LastBootAlive: s.LastBootAlive, FirstSeen: s.FirstSeen,
		LastSeen: s.LastSeen, EndedAt: s.EndedAt, EndReason: s.EndReason, Origin: s.Origin,
		Notes: s.Notes, PRState: s.PRState, PRReview: s.PRReview, PRDraft: s.PRDraft,
		PRCheckedAt: s.PRCheckedAt, Feature: s.Feature, Task: s.Task, DoneAt: s.DoneAt,
		Archived: s.Archived,

		DisplayTitle: s.DisplayTitle(),
		ResumeCmd:    resumeCommandFor(s),
	}
	if s.LastSeen > 0 {
		j.AgeSeconds = int64(now.Sub(time.UnixMilli(s.LastSeen)) / time.Second)
	}
	if hit != nil {
		j.PromptHit = &promptHitJSON{Count: hit.Count, Snippet: hit.Snippet, TS: hit.TS}
	}
	return j
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // URLs and prompts, not markup
	return enc.Encode(v)
}

// ---------------------------------------------------------------------------
// list
// ---------------------------------------------------------------------------

var lifecycleStates = map[string]bool{
	"live": true, "crashed": true, "parked": true, "ended": true, "done": true, "archived": true,
}

func cmdList(args []string) int {
	return withDB(func(db *ledger.DB) int { return runList(db, args, os.Stdout, os.Stderr) })
}

// runList filters the ledger with the same query language as the picker's
// search. Text output keeps the historical 60-row default; --json defaults to
// everything, because a script that silently sees the first 60 rows is a bug
// waiting to happen.
func runList(db *ledger.DB, args []string, out, errw io.Writer) int {
	c, err := parseCLIArgs(args)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	// `list crashed` predates the query language; a lone state name keeps
	// meaning the state rather than free text that happens to spell it.
	if len(c.rest) == 1 && lifecycleStates[strings.ToLower(c.rest[0])] {
		c.rest[0] = "state:" + strings.ToLower(c.rest[0])
	}
	q := query.Parse(strings.Join(c.rest, " "))

	list, err := db.ListWith(ledger.ListOpts{IncludeArchived: true})
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	if len(list) == 0 && !c.json {
		fmt.Fprintln(out, "ledger is empty. run `claude-lord backfill` first.")
		return 0
	}
	var hits map[string]ledger.PromptHit
	if text := q.Text(); text != "" {
		if hits, err = db.SearchPrompts(text, 0); err != nil {
			fmt.Fprintln(errw, "prompt search:", err)
			return 1
		}
	}

	now := time.Now()
	var matched []ledger.Session
	for _, s := range list {
		if (c.all || curatedVisible(s, q)) && q.Match(s, now, hits) {
			matched = append(matched, s)
		}
	}

	limit := c.limit
	if limit < 0 {
		limit = 60
		if c.json {
			limit = 0
		}
	}
	total := len(matched)
	if limit > 0 && total > limit {
		matched = matched[:limit]
	}

	if c.json {
		arr := make([]sessionJSON, 0, len(matched))
		for _, s := range matched {
			var hp *ledger.PromptHit
			if h, ok := hits[s.SessionID]; ok {
				hp = &h
			}
			arr = append(arr, toJSON(s, now, hp))
		}
		if err := writeJSON(out, arr); err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
		return 0
	}
	if total == 0 {
		fmt.Fprintln(out, "no sessions match.")
		return 0
	}
	printIDList(out, matched)
	if total > len(matched) {
		// Never truncate silently: say how much is hidden and how to see it.
		fmt.Fprintf(out, "(showing %d of %d — --limit 0 for all)\n", len(matched), total)
	}
	return 0
}

// ---------------------------------------------------------------------------
// search
// ---------------------------------------------------------------------------

func cmdSearch(args []string) int {
	return withDB(func(db *ledger.DB) int { return runSearch(db, args, os.Stdout, os.Stderr) })
}

type searchResult struct {
	s   ledger.Session
	hit ledger.PromptHit
}

// runSearch answers "which session did I ask about X in?" from the prompt
// index alone. Unlike list, it reaches archived and done sessions too: the
// question is about history, and hiding put-away work would hide the answer.
func runSearch(db *ledger.DB, args []string, out, errw io.Writer) int {
	c, err := parseCLIArgs(args)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	text := strings.Join(c.rest, " ")
	if strings.TrimSpace(text) == "" {
		fmt.Fprintln(errw, "usage: claude-lord search <text...> [--json] [--limit N]")
		return 2
	}
	hits, err := db.SearchPrompts(text, 0)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	list, err := db.ListWith(ledger.ListOpts{IncludeArchived: true})
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	var res []searchResult
	for _, s := range list {
		if h, ok := hits[s.SessionID]; ok {
			res = append(res, searchResult{s, h})
		}
	}
	// Most recent matching prompt first: the session you asked most recently
	// is the one you are most likely looking for.
	sort.SliceStable(res, func(i, j int) bool { return res[i].hit.TS > res[j].hit.TS })
	if c.limit > 0 && len(res) > c.limit {
		res = res[:c.limit]
	}

	now := time.Now()
	if c.json {
		arr := make([]sessionJSON, 0, len(res))
		for _, r := range res {
			h := r.hit
			arr = append(arr, toJSON(r.s, now, &h))
		}
		if err := writeJSON(out, arr); err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
		return 0
	}
	if len(res) == 0 {
		fmt.Fprintln(out, "no prompts match.")
		return 0
	}
	for _, r := range res {
		n := ""
		if r.hit.Count > 1 {
			n = fmt.Sprintf("  (%d prompts)", r.hit.Count)
		}
		fmt.Fprintf(out, "%s  %-5s %s%s\n", r.s.SessionID[:min(8, len(r.s.SessionID))],
			age(r.s.LastSeen), r.s.DisplayTitle(), n)
		fmt.Fprintf(out, "          %s\n", tildeHome(r.s.Cwd))
		fmt.Fprintf(out, "          » %s\n\n", r.hit.Snippet)
	}
	return 0
}

// ---------------------------------------------------------------------------
// show
// ---------------------------------------------------------------------------

func cmdShow(args []string) int {
	return withDB(func(db *ledger.DB) int { return runShow(db, args, os.Stdout, os.Stderr) })
}

func runShow(db *ledger.DB, args []string, out, errw io.Writer) int {
	c, err := parseCLIArgs(args)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	if len(c.rest) != 1 {
		fmt.Fprintln(errw, "usage: claude-lord show <id-prefix> [--json]")
		return 2
	}
	id, err := db.ResolveID(c.rest[0])
	if err != nil {
		fmt.Fprintln(errw, "claude-lord:", err)
		return 1
	}
	s, err := db.Get(id)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	if c.json {
		if err := writeJSON(out, toJSON(s, time.Now(), nil)); err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
		return 0
	}
	printDetail(out, s)
	return 0
}

// printDetail is the CLI twin of the picker's detail pane, with nothing
// truncated: this is where the whole goal and message can be read.
func printDetail(w io.Writer, s ledger.Session) {
	fmt.Fprintln(w, s.DisplayTitle())
	field := func(k, v string) {
		if v != "" {
			fmt.Fprintf(w, "  %-10s %s\n", k, v)
		}
	}
	state := s.State
	if s.EndReason != "" {
		state += " (" + s.EndReason + ")"
	}
	field("id", s.SessionID)
	field("state", state)
	if s.DoneAt > 0 {
		field("done", absTime(s.DoneAt))
	}
	if s.Archived {
		field("archived", "yes")
	}
	field("cwd", s.Cwd)
	if _, err := os.Stat(s.Cwd); err != nil {
		field("", "(cwd missing)")
	}
	if s.IsWorktree {
		field("worktree", s.WorktreeRoot)
	}
	field("repo", s.RepoRoot)
	if s.Branch != "HEAD" {
		field("branch", s.Branch)
	}
	field("feature", s.Feature)
	field("task", s.Task)
	if s.PRUrl != "" {
		field("pr", s.PRUrl)
		field("", prDescription(s))
	}
	if s.UserTitle != "" && s.Title != "" && s.Title != s.UserTitle {
		field("ai title", s.Title)
	}
	field("first", absTime(s.FirstSeen))
	field("last", absTime(s.LastSeen)+"  ("+age(s.LastSeen)+" ago)")
	if s.EndedAt > 0 {
		field("ended", absTime(s.EndedAt))
	}
	field("notes", s.Notes)
	field("goal", strings.TrimSpace(s.Goal))
	field("last msg", strings.TrimSpace(s.LastMsg))
	field("resume", resumeCommandFor(s))
}
