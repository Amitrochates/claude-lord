package query

import (
	"testing"
	"time"

	"github.com/Amitrochates/claude-lord/internal/ledger"
)

var now = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) int64 { return now.Add(-d).UnixMilli() }

// fixture is a small ledger covering every field the language can reach.
var fixture = []ledger.Session{
	{
		SessionID: "aaaa1111-0000", Cwd: "/src/backend/.worktrees/rate-card",
		RepoRoot: "/src/backend", IsWorktree: true, Branch: "feat/rate-card",
		Title: "Rate card margins", Goal: "add margin column", State: "live",
		PRUrl: "https://github.com/o/backend/pull/7", PRState: "OPEN",
		PRReview: "CHANGES_REQUESTED", PRDraft: true,
		Feature: "rate-card", Task: "T-042", LastSeen: ago(2 * time.Hour),
	},
	{
		SessionID: "bbbb2222-0000", Cwd: "/src/frontend", RepoRoot: "/src/frontend",
		Branch: "staging", Title: "Lifecycle UI", LastMsg: "fix the Kanban drag",
		State: "parked", PRUrl: "https://github.com/o/frontend/pull/9",
		PRState: "MERGED", PRReview: "APPROVED", Notes: "ship after demo",
		DoneAt: 1, LastSeen: ago(3 * 24 * time.Hour),
	},
	{
		SessionID: "cccc3333-0000", Cwd: "/gone/scratch", Title: "old experiment",
		State: "crashed", Archived: true, LastSeen: ago(30 * 24 * time.Hour),
	},
	{
		SessionID: "dddd4444-0000", Cwd: "/src/docs", RepoRoot: "/src/docs",
		UserTitle: "Docs vault", Title: "ai name", State: "ended",
		LastSeen: ago(10 * 24 * time.Hour),
	},
}

func TestMatch(t *testing.T) {
	orig := pathExists
	pathExists = func(p string) bool { return p != "/gone/scratch" }
	t.Cleanup(func() { pathExists = orig })

	for _, tc := range []struct {
		q    string
		hits map[string]ledger.PromptHit
		want string // matching sessions by first letter of id
	}{
		{"", nil, "abcd"},
		{"   ", nil, "abcd"},

		// Free text, across fields, case-insensitive.
		{"rate", nil, "a"},
		{"MARGIN", nil, "a"},
		{"kanban", nil, "b"},
		{"demo", nil, "b"},            // notes
		{"docs vault", nil, "d"},      // two words, both in the user title
		{`"docs vault"`, nil, "d"},    // phrase
		{`"vault docs"`, nil, ""},     // phrase order matters
		{"cccc3333", nil, "c"},        // session id
		{"T-042", nil, "a"},           // task via free text
		{"ai name", nil, "d"},         // AI title still searchable under a user title
		{"-rate", nil, "bcd"},         // negated free text
		{`-"docs vault"`, nil, "abc"}, // negated phrase

		// Prompt hits satisfy free text; negation ignores them.
		{"zebra", map[string]ledger.PromptHit{"cccc3333-0000": {Count: 1}}, "c"},
		{"zebra", nil, ""},
		{"-zebra", map[string]ledger.PromptHit{"cccc3333-0000": {Count: 1}}, "abcd"},
		{"zebra state:live", map[string]ledger.PromptHit{"cccc3333-0000": {}}, ""},

		// Field keys.
		{"repo:backend", nil, "a"},
		{"repo:BACK", nil, "a"},
		{"repo:scratch", nil, "c"}, // no repo root: falls back to cwd
		{"repo:src", nil, ""},      // basename only, not the whole path
		{"branch:feat/", nil, "a"},
		{"feature:rate", nil, "a"},
		{"task:t-04", nil, "a"},
		{"id:BBBB", nil, "b"},
		{"id:2222", nil, ""}, // prefix, not substring

		{"state:live", nil, "a"},
		{"state:parked", nil, "b"},
		{"state:crashed", nil, "c"},
		{"state:ended", nil, "d"},
		{"state:done", nil, "b"},
		{"state:archived", nil, "c"},
		{"-state:live", nil, "bcd"},

		{"pr:any", nil, "ab"},
		{"pr:none", nil, "cd"},
		{"pr:open", nil, "a"},
		{"pr:merged", nil, "b"},
		{"pr:closed", nil, ""},
		{"pr:draft", nil, "a"},
		{"pr:approved", nil, "b"},
		{"pr:changes", nil, "a"},
		{"-pr:merged", nil, "acd"},

		{"age:<1d", nil, "a"},
		{"age:<4d", nil, "ab"},
		{"age:>1w", nil, "cd"},
		{"age:>2w", nil, "c"},
		{"age:<3h", nil, "a"},
		{"age:5", nil, "ab"}, // bare number: days, younger-than
		{"-age:<4d", nil, "cd"},

		{"is:worktree", nil, "a"},
		{"is:missing", nil, "c"},
		{"is:done", nil, "b"},
		{"is:archived", nil, "c"},
		{"is:noted", nil, "b"},
		{"-is:worktree", nil, "bcd"},

		// AND combination.
		{"pr:any -pr:merged", nil, "a"},
		{"state:live repo:backend rate", nil, "a"},
		{"state:live repo:frontend", nil, ""},
		{"IS:WORKTREE STATE:LIVE", nil, "a"},

		// Malformed input degrades, never errors.
		{"foo:bar", nil, ""}, // unknown key: free text "foo:bar"
		{"github.com/o/backend", nil, ""},
		{"staging", nil, "b"},    // plain word
		{"state:bogus", nil, ""}, // bad value: free text, matches nothing
		{"age:soon", nil, ""},
		{"age:<", nil, ""},
		{"repo:", nil, "abcd"},         // empty value: ignored while typing
		{"-", nil, "abcd"},             // lone dash: ignored
		{`"`, nil, "abcd"},             // lone quote: ignored
		{`"unterminated phr`, nil, ""}, // runs to end of input
		{`repo:"back"`, nil, "a"},      // quoted value
		{`"state:live"`, nil, ""},      // quoted: a phrase, not a key
		{"https://x", nil, ""},         // unknown key "https"
	} {
		t.Run(tc.q, func(t *testing.T) {
			q := Parse(tc.q)
			got := ""
			for _, s := range fixture {
				if q.Match(s, now, tc.hits) {
					got += s.SessionID[:1]
				}
			}
			if got != tc.want {
				t.Errorf("Parse(%q) matched %q, want %q (terms %+v)", tc.q, got, tc.want, q.terms)
			}
		})
	}
}

func TestTextAndIsEmpty(t *testing.T) {
	for _, tc := range []struct {
		q, text string
		empty   bool
	}{
		{"", "", true},
		{"repo:", "", true},
		{"-", "", true},
		{"state:live", "", false},
		{"rate card state:live", "rate card", false},
		{`"rate card" -wip margin`, `"rate card" margin`, false},
		{"foo:bar", "foo:bar", false},
		{"Kanban", "Kanban", false}, // case preserved for display
	} {
		q := Parse(tc.q)
		if got := q.Text(); got != tc.text {
			t.Errorf("Parse(%q).Text() = %q, want %q", tc.q, got, tc.text)
		}
		if got := q.IsEmpty(); got != tc.empty {
			t.Errorf("Parse(%q).IsEmpty() = %v, want %v", tc.q, got, tc.empty)
		}
	}
}

func TestWantsArchived(t *testing.T) {
	for q, want := range map[string]bool{
		"":                false,
		"state:archived":  true,
		"is:archived foo": true,
		"-is:archived":    false,
		"archived":        false,
	} {
		if got := Parse(q).WantsArchived(); got != want {
			t.Errorf("Parse(%q).WantsArchived() = %v, want %v", q, got, want)
		}
	}
}

func TestParseAge(t *testing.T) {
	for _, tc := range []struct {
		in   string
		less bool
		d    time.Duration
		ok   bool
	}{
		{"<3d", true, 72 * time.Hour, true},
		{">2w", false, 14 * 24 * time.Hour, true},
		{"12h", true, 12 * time.Hour, true},
		{"1.5d", true, 36 * time.Hour, true},
		{"4", true, 96 * time.Hour, true},
		{"", false, 0, false},
		{"<", false, 0, false},
		{"d", false, 0, false},
		{">-1d", false, 0, false},
		{"3y", false, 0, false},
	} {
		less, d, ok := parseAge(tc.in)
		if ok != tc.ok || (ok && (less != tc.less || d != tc.d)) {
			t.Errorf("parseAge(%q) = %v %v %v, want %v %v %v", tc.in, less, d, ok, tc.less, tc.d, tc.ok)
		}
	}
}
