package ledger

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func histLine(sid string, ts int64, text string) string {
	return fmt.Sprintf(`{"display":%q,"pastedContents":{},"timestamp":%d,"project":"/p","sessionId":%q}`+"\n",
		text, ts, sid)
}

func appendFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func promptCount(t *testing.T, db *DB) int {
	t.Helper()
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM prompts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustIndex(t *testing.T, db *DB, path string, want int) {
	t.Helper()
	got, err := db.IndexPrompts(path)
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	if got != want {
		t.Fatalf("added %d, want %d", got, want)
	}
}

func TestIndexPromptsIsIncremental(t *testing.T) {
	db := openTemp(t)
	path := filepath.Join(t.TempDir(), "history.jsonl")

	mustIndex(t, db, path, 0) // missing file is not an error

	appendFile(t, path, histLine("s1", 1, "fix the rate card")+histLine("s2", 2, "deploy staging"))
	mustIndex(t, db, path, 2)
	mustIndex(t, db, path, 0) // unchanged: nothing re-added

	// A half-written line is a writer mid-append: skip it now, index it whole
	// once it is finished — never twice, never truncated.
	full := histLine("s1", 3, "rate card margins")
	appendFile(t, path, "not json\n"+histLine("", 4, "no session")+full[:20])
	mustIndex(t, db, path, 0)
	appendFile(t, path, full[20:])
	mustIndex(t, db, path, 1)

	if n := promptCount(t, db); n != 3 {
		t.Errorf("prompts = %d, want 3", n)
	}
	hits, err := db.SearchPrompts("margins", 0)
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := hits["s1"]; !ok || h.TS != 3 {
		t.Errorf("completed line not searchable: %+v", hits)
	}
}

// A file that shrank or was replaced invalidates the offset. The index must
// then mirror the new file exactly — no leftovers from the old one.
func TestIndexPromptsResetsOnShrinkOrReplace(t *testing.T) {
	db := openTemp(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "history.jsonl")

	appendFile(t, path, histLine("old", 1, "alpha")+histLine("old", 2, "beta")+histLine("old", 3, "gamma"))
	mustIndex(t, db, path, 3)

	// Truncate and rewrite smaller, same inode.
	if err := os.WriteFile(path, []byte(histLine("new", 9, "delta")), 0o644); err != nil {
		t.Fatal(err)
	}
	mustIndex(t, db, path, 1)
	if n := promptCount(t, db); n != 1 {
		t.Fatalf("after shrink: %d prompts, want 1", n)
	}
	if hits, _ := db.SearchPrompts("alpha", 0); len(hits) != 0 {
		t.Errorf("stale FTS rows survived reset: %v", hits)
	}

	// Replace wholesale (new inode) with a LARGER file: size alone would miss it.
	repl := filepath.Join(dir, "next.jsonl")
	appendFile(t, repl, histLine("r", 1, "one")+histLine("r", 2, "two")+histLine("r", 3, "three"))
	if err := os.Rename(repl, path); err != nil {
		t.Fatal(err)
	}
	mustIndex(t, db, path, 3)
	if n := promptCount(t, db); n != 3 {
		t.Fatalf("after replace: %d prompts, want 3", n)
	}
	if hits, _ := db.SearchPrompts("delta", 0); len(hits) != 0 {
		t.Errorf("replaced file's rows survived: %v", hits)
	}
}

func TestSearchPrompts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	appendFile(t, path,
		histLine("a", 1, "look at the rate card service")+
			histLine("a", 2, "rate card: add margin column")+
			histLine("b", 3, "foo:bar is the config key")+
			histLine("c", 4, "unrelated\nmultiline prompt about tariffcards"))

	for _, fts := range []bool{true, false} {
		t.Run(fmt.Sprintf("fts=%v", fts), func(t *testing.T) {
			db := openTemp(t)
			db.HasFTS = fts
			mustIndex(t, db, path, 4)

			for _, tc := range []struct {
				q    string
				want string // sorted session ids
			}{
				{"rate card", "[a]"},
				{"RATE", "[a]"},
				{"rate margin", "[a]"},
				{`"rate card"`, "[a]"},
				{"tariffcard", "[c]"}, // prefix in FTS, substring in LIKE
				{"foo:bar", "[b]"},
				{`"`, "[]"},
				{`""`, "[]"},
				{`" : ( ) * -`, "[]"},
				{"AND", "[]"},
				{"NEAR(", "[]"},
				{`col:x "unterminated`, "[]"},
				{"", "[]"},
			} {
				hits, err := db.SearchPrompts(tc.q, 0)
				if err != nil {
					t.Errorf("%q: %v", tc.q, err)
					continue
				}
				var ids []string
				for id := range hits {
					ids = append(ids, id)
				}
				if got := fmt.Sprint(sorted(ids)); got != tc.want {
					t.Errorf("%q: got %s, want %s", tc.q, got, tc.want)
				}
			}

			hits, _ := db.SearchPrompts("rate", 0)
			if h := hits["a"]; h.Count != 2 || !strings.Contains(strings.ToLower(h.Snippet), "rate") {
				t.Errorf("hit a = %+v", h)
			}
			hits, _ = db.SearchPrompts("multiline", 0)
			if strings.Contains(hits["c"].Snippet, "\n") {
				t.Errorf("snippet not one line: %q", hits["c"].Snippet)
			}
			if hits, _ := db.SearchPrompts("r", 1); len(hits) != 1 {
				t.Errorf("limit 1 returned %d sessions", len(hits))
			}
		})
	}
}

// Prompts indexed before the FTS table existed must become searchable once it
// does, rather than only prompts added afterwards.
func TestFTSRebuildsOverExistingPrompts(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ledger.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	hist := filepath.Join(t.TempDir(), "history.jsonl")
	appendFile(t, hist, histLine("a", 1, "zebra crossing"))
	db.HasFTS = false
	mustIndex(t, db, hist, 1)
	if _, err := db.sql.Exec(`DROP TABLE prompts_fts`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	hits, err := db2.SearchPrompts("zebra", 0)
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits = %v, err = %v", hits, err)
	}
}

func TestSearchTermsAndFTSMatch(t *testing.T) {
	for _, tc := range []struct {
		in, terms, match string
	}{
		{"foo bar", "[foo bar]", `"foo"* "bar"*`},
		{`"foo  bar" baz`, "[foo bar baz]", `"foo bar"* "baz"*`},
		{"foo:bar", "[foo:bar]", `"foo:bar"*`},
		{`say "hi`, "[say hi]", `"say"* "hi"*`},
		{`" ( ) -`, "[]", ``},
		{"naïve café", "[naïve café]", `"naïve"* "café"*`},
	} {
		terms := SearchTerms(tc.in)
		if got := fmt.Sprint(terms); got != tc.terms {
			t.Errorf("SearchTerms(%q) = %s, want %s", tc.in, got, tc.terms)
		}
		if got := FTSMatch(terms); got != tc.match {
			t.Errorf("FTSMatch(%q) = %s, want %s", tc.in, got, tc.match)
		}
	}
}

func sorted(s []string) []string {
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
	return s
}
