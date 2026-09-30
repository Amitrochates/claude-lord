// Package query implements the filter language typed into the session list.
//
// The language is deliberately small and forgiving, because it is typed live
// with results updating on every keystroke:
//
//   - Tokens are whitespace-separated and AND-combined. Keys and values are
//     case-insensitive.
//   - key:value tokens filter on a field: repo: branch: state: pr: age:
//     feature: task: is: id:
//   - A leading '-' negates any token, including free text and phrases.
//   - "double quotes" group words into one phrase; key:"a b" works too.
//   - Anything else is free text, matched as a substring across the
//     session's descriptive fields — or satisfied by a prompt-search hit.
//
// Nothing is ever a parse error. Half-typed input must not blank the list or
// flash a message, so: an unknown key (foo:bar) is free text; a known key
// with an unrecognised value (state:bogus, age:soon) is also free text, which
// visibly matches nothing rather than silently doing something else; and a
// known key with no value yet (repo:) is ignored until the user types one.
package query

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// Query is a parsed filter. The zero value matches everything.
type Query struct {
	terms []term
}

type term struct {
	key  string // "" for free text
	val  string // lower-cased
	raw  string // free text as typed, for Text()
	neg  bool
	less bool          // age: true for '<', false for '>'
	age  time.Duration // age: threshold
}

// pathExists is swapped out in tests; is:missing must not depend on the disk
// of whoever runs them.
var pathExists = func(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Parse turns user input into a Query. It never fails; see the package doc
// for how malformed input degrades.
func Parse(s string) Query {
	var q Query
	for _, tok := range tokenize(s) {
		if t, ok := parseTerm(tok); ok {
			q.terms = append(q.terms, t)
		}
	}
	return q
}

// token is one whitespace-delimited unit with its quotes removed. quoted
// records that it began with a quote (after any '-'), which makes it a phrase
// that is never interpreted as key:value.
type token struct {
	text   string
	neg    bool
	quoted bool
}

// tokenize splits on whitespace outside double quotes. An unterminated quote
// runs to the end of the input — the user is still typing it.
func tokenize(s string) []token {
	var out []token
	var cur strings.Builder
	var tok token
	started, inQuote := false, false
	flush := func() {
		if started {
			tok.text = cur.String()
			out = append(out, tok)
		}
		cur.Reset()
		tok, started = token{}, false
	}
	for _, r := range s {
		switch {
		case r == '"':
			if !started || (tok.neg && cur.Len() == 0) {
				tok.quoted = true
			}
			started, inQuote = true, !inQuote
		case !inQuote && (r == ' ' || r == '\t' || r == '\n'):
			flush()
		case r == '-' && !started:
			tok.neg, started = true, true
		default:
			started = true
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func parseTerm(tk token) (term, bool) {
	text := strings.TrimSpace(tk.text)
	if text == "" {
		return term{}, false // a lone '-' or '""'
	}
	free := term{val: strings.ToLower(text), raw: text, neg: tk.neg}
	if tk.quoted {
		return free, true
	}
	i := strings.IndexByte(text, ':')
	if i <= 0 {
		return free, true
	}
	key, val := strings.ToLower(text[:i]), strings.ToLower(strings.TrimSpace(text[i+1:]))
	if !knownKeys[key] {
		return free, true
	}
	if val == "" {
		return term{}, false // "repo:" mid-typing
	}
	t := term{key: key, val: val, neg: tk.neg}
	if !t.valid() {
		return free, true
	}
	return t, true
}

var knownKeys = map[string]bool{
	"repo": true, "branch": true, "state": true, "pr": true, "age": true,
	"feature": true, "task": true, "is": true, "id": true,
}

var enumValues = map[string]map[string]bool{
	"state": set("live", "parked", "crashed", "ended", "done", "archived"),
	"pr":    set("any", "none", "open", "merged", "closed", "draft", "approved", "changes", "review"),
	"is":    set("worktree", "missing", "done", "archived", "noted"),
}

func set(vs ...string) map[string]bool {
	m := make(map[string]bool, len(vs))
	for _, v := range vs {
		m[v] = true
	}
	return m
}

// valid checks the value against its key, parsing age thresholds in place.
func (t *term) valid() bool {
	if vals, ok := enumValues[t.key]; ok {
		return vals[t.val]
	}
	if t.key == "age" {
		var ok bool
		t.less, t.age, ok = parseAge(t.val)
		return ok
	}
	return true // substring and prefix keys accept anything
}

// parseAge reads "<3d", ">2w", "12h" or "5" (days). A bare threshold means
// "younger than", the question usually being asked ("what did I touch lately").
func parseAge(v string) (less bool, d time.Duration, ok bool) {
	less = true
	switch {
	case strings.HasPrefix(v, "<"):
		v = v[1:]
	case strings.HasPrefix(v, ">"):
		less, v = false, v[1:]
	}
	unit := 24 * time.Hour
	if v != "" {
		switch v[len(v)-1] {
		case 'h':
			unit, v = time.Hour, v[:len(v)-1]
		case 'd':
			v = v[:len(v)-1]
		case 'w':
			unit, v = 7*24*time.Hour, v[:len(v)-1]
		}
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n < 0 {
		return false, 0, false
	}
	return less, time.Duration(n * float64(unit)), true
}

// IsEmpty reports whether the query filters nothing.
func (q Query) IsEmpty() bool { return len(q.terms) == 0 }

// Text returns the positive free-text part, to be sent to prompt search.
// Multi-word phrases are re-quoted so the search keeps them together.
// Negated free text is left out: "sessions whose prompts do NOT mention x"
// is not something a prompt index can answer in one query.
func (q Query) Text() string {
	var parts []string
	for _, t := range q.terms {
		if t.key != "" || t.neg {
			continue
		}
		if strings.ContainsAny(t.raw, " \t") {
			parts = append(parts, `"`+t.raw+`"`)
		} else {
			parts = append(parts, t.raw)
		}
	}
	return strings.Join(parts, " ")
}

// WantsArchived reports whether the query asks for archived sessions, which a
// caller normally leaves out of the list it filters.
func (q Query) WantsArchived() bool {
	for _, t := range q.terms {
		if !t.neg && ((t.key == "state" || t.key == "is") && t.val == "archived") {
			return true
		}
	}
	return false
}

// Match reports whether s satisfies every term. promptHits (may be nil) is
// the result of prompt search for q.Text(): a session in it satisfies all
// positive free text, since the search required every term to match.
func (q Query) Match(s ledger.Session, now time.Time, promptHits map[string]ledger.PromptHit) bool {
	var hay string // built lazily; most queries are key:value only
	for _, t := range q.terms {
		var ok bool
		if t.key == "" {
			if _, hit := promptHits[s.SessionID]; hit && !t.neg {
				ok = true
			} else {
				if hay == "" {
					hay = haystack(s)
				}
				ok = strings.Contains(hay, t.val)
			}
		} else {
			ok = t.matchKey(s, now)
		}
		if ok == t.neg {
			return false
		}
	}
	return true
}

// haystack is every field free text searches, lower-cased and joined with a
// separator no typed query can contain, so a match cannot straddle two fields.
func haystack(s ledger.Session) string {
	return strings.ToLower(strings.Join([]string{
		s.DisplayTitle(), s.Title, s.Goal, s.LastMsg, s.Branch, s.Cwd,
		s.Notes, s.SessionID, s.Feature, s.Task,
	}, "\x00"))
}

func (t term) matchKey(s ledger.Session, now time.Time) bool {
	switch t.key {
	case "repo":
		root := s.RepoRoot
		if root == "" {
			root = s.Cwd
		}
		return contains(filepath.Base(root), t.val)
	case "branch":
		return contains(s.Branch, t.val)
	case "feature":
		return contains(s.Feature, t.val)
	case "task":
		return contains(s.Task, t.val)
	case "id":
		return strings.HasPrefix(strings.ToLower(s.SessionID), t.val)
	case "state":
		switch t.val {
		case "done":
			return s.DoneAt > 0
		case "archived":
			return s.Archived
		}
		return s.State == t.val
	case "is":
		switch t.val {
		case "worktree":
			return s.IsWorktree
		case "missing":
			return s.Cwd != "" && !pathExists(s.Cwd)
		case "done":
			return s.DoneAt > 0
		case "archived":
			return s.Archived
		case "noted":
			return strings.TrimSpace(s.Notes) != ""
		}
	case "pr":
		return matchPR(s, t.val)
	case "age":
		age := now.Sub(time.UnixMilli(s.LastSeen))
		if t.less {
			return age < t.age
		}
		return age > t.age
	}
	return false
}

func matchPR(s ledger.Session, v string) bool {
	switch v {
	case "any":
		return s.PRUrl != ""
	case "none":
		return s.PRUrl == ""
	case "open", "merged", "closed":
		return strings.EqualFold(s.PRState, v)
	case "draft":
		return s.PRDraft
	case "approved":
		return strings.EqualFold(s.PRReview, "APPROVED")
	case "changes":
		return strings.EqualFold(s.PRReview, "CHANGES_REQUESTED")
	case "review":
		return strings.EqualFold(s.PRReview, "REVIEW_REQUIRED")
	}
	return false
}

func contains(field, lowerNeedle string) bool {
	return strings.Contains(strings.ToLower(field), lowerNeedle)
}
