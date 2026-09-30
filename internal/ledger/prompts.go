package ledger

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"

	"github.com/Amitrochates/claude-lord/internal/claudefs"
)

// The prompt index: every human prompt from history.jsonl, searchable.
//
// The transcript parser keeps one message per session — the last — so the
// question "which session did I ask about the rate card in?" had no answer
// unless it happened to be the most recent thing typed there. history.jsonl
// already records every prompt with its sessionId; indexing it is the cheap,
// durable way to answer that without opening a single transcript.

// PromptHit summarises how one session matched a prompt search.
type PromptHit struct {
	Count   int    // matching prompts in the session
	Snippet string // excerpt of the best-ranked matching prompt
	TS      int64  // unix ms of the prompt the snippet came from
}

// IndexPrompts brings the prompt index up to date with historyPath and
// returns how many prompts it added.
//
// Incremental by byte offset: history.jsonl is append-only, so everything
// before the watermark is already indexed and a scan every 60s costs a stat.
// If the file is not the one the watermark describes — different path or
// inode, or smaller than before — the offset is meaningless and the index is
// rebuilt from byte 0. (A same-inode rewrite that ends up LARGER than before
// is undetectable without hashing content; nothing is known to do that.)
//
// A missing file is not an error: a machine that has never run Claude Code
// simply has nothing to index.
func (d *DB) IndexPrompts(historyPath string) (added int, err error) {
	ident, err := claudefs.StatIdentity(historyPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}

	var wm struct {
		path              string
		inode, size, read int64
	}
	err = d.sql.QueryRow(
		`SELECT path, inode, size, read_to FROM prompt_watermark WHERE id = 1`,
	).Scan(&wm.path, &wm.inode, &wm.size, &wm.read)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return 0, fmt.Errorf("read prompt watermark: %w", err)
	}
	fresh := errors.Is(err, sql.ErrNoRows)
	reset := fresh || wm.path != historyPath || wm.inode != int64(ident.Inode) ||
		ident.Size < wm.size || ident.Size < wm.read
	if !reset && ident.Size == wm.size {
		return 0, nil // unchanged — the common path, and we never open the file
	}

	from := wm.read
	if reset {
		from = 0
	}
	prompts, readTo, rerr := claudefs.ReadPromptsFrom(historyPath, from)
	if rerr != nil && readTo == from {
		return 0, fmt.Errorf("read history: %w", rerr)
	}
	// On a mid-file read error, keep what was read: readTo stops exactly after
	// it, so the next call resumes at the failure rather than skipping past it.

	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	if reset {
		if _, err := tx.Exec(`DELETE FROM prompts`); err != nil {
			return 0, err
		}
		if d.HasFTS {
			if _, err := tx.Exec(`INSERT INTO prompts_fts(prompts_fts) VALUES('delete-all')`); err != nil {
				return 0, err
			}
		}
	}
	for _, p := range prompts {
		res, err := tx.Exec(`INSERT INTO prompts(session_id, ts, text) VALUES(?,?,?)`,
			p.SessionID, p.TS, p.Text)
		if err != nil {
			return 0, fmt.Errorf("insert prompt: %w", err)
		}
		if d.HasFTS {
			rowid, err := res.LastInsertId()
			if err != nil {
				return 0, err
			}
			if _, err := tx.Exec(`INSERT INTO prompts_fts(rowid, text) VALUES(?,?)`, rowid, p.Text); err != nil {
				return 0, fmt.Errorf("index prompt: %w", err)
			}
		}
	}
	// The file may have grown between the stat and the read; recording the
	// larger of the two keeps the shrink check from firing on our own lag.
	size := max(ident.Size, readTo)
	if _, err := tx.Exec(`
		INSERT INTO prompt_watermark(id, path, inode, size, read_to, indexed_at)
		VALUES(1, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET path=excluded.path, inode=excluded.inode,
			size=excluded.size, read_to=excluded.read_to, indexed_at=excluded.indexed_at`,
		historyPath, int64(ident.Inode), size, readTo, NowMS()); err != nil {
		return 0, fmt.Errorf("write prompt watermark: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(prompts), rerr
}

// SearchPrompts finds sessions whose prompts contain every term of q, keyed by
// session id. limit caps the number of sessions (best first); 0 = no limit.
//
// q is user input, not FTS5 syntax: every term is quoted before it reaches
// MATCH, so "foo:bar", a stray quote or a bare AND can never become a column
// filter, an operator or a syntax error. Terms match as prefixes, so results
// appear while a word is still being typed. Without FTS5 the same terms fall
// back to substring LIKE.
func (d *DB) SearchPrompts(q string, limit int) (map[string]PromptHit, error) {
	terms := SearchTerms(q)
	out := map[string]PromptHit{}
	if len(terms) == 0 {
		return out, nil
	}

	var rows *sql.Rows
	var err error
	if d.HasFTS {
		rows, err = d.sql.Query(`
			SELECT p.session_id, p.ts, snippet(prompts_fts, 0, '', '', '…', 16)
			  FROM prompts_fts JOIN prompts p ON p.id = prompts_fts.rowid
			 WHERE prompts_fts MATCH ?
			 ORDER BY rank`, FTSMatch(terms))
	} else {
		where, args := likeWhere(terms)
		rows, err = d.sql.Query(`
			SELECT session_id, ts, text FROM prompts WHERE `+where+` ORDER BY ts DESC`, args...)
	}
	if err != nil {
		return nil, fmt.Errorf("search prompts: %w", err)
	}
	defer rows.Close()

	// Rows arrive best first, so the first row per session carries its best
	// snippet, and first-seen order is the session ranking.
	var order []string
	for rows.Next() {
		var sid, text string
		var ts int64
		if err := rows.Scan(&sid, &ts, &text); err != nil {
			return nil, err
		}
		h, seen := out[sid]
		if !seen {
			order = append(order, sid)
			h.TS = ts
			if d.HasFTS {
				h.Snippet = oneLine(text)
			} else {
				h.Snippet = excerpt(text, terms[0], 60)
			}
		}
		h.Count++
		out[sid] = h
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if limit > 0 && len(order) > limit {
		for _, sid := range order[limit:] {
			delete(out, sid)
		}
	}
	return out, nil
}

// SearchTerms splits free text into search terms. A double-quoted run is one
// term (a phrase); an unterminated quote runs to the end of the input. Terms
// with no letter or digit are dropped — they tokenize to nothing in FTS5, and
// an empty phrase is either an error or a match-everything, neither wanted.
func SearchTerms(q string) []string {
	var terms []string
	add := func(t string) {
		t = strings.Join(strings.Fields(t), " ")
		if strings.IndexFunc(t, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0 {
			terms = append(terms, t)
		}
	}
	var cur strings.Builder
	inQuote := false
	for _, r := range q {
		switch {
		case r == '"':
			add(cur.String())
			cur.Reset()
			inQuote = !inQuote
		case unicode.IsSpace(r) && !inQuote:
			add(cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	add(cur.String())
	return terms
}

// FTSMatch renders terms as an FTS5 MATCH expression that is always valid:
// each term becomes a quoted string (FTS5 escapes '"' by doubling it) with a
// trailing '*' for prefix matching, and adjacent strings are implicitly ANDed.
// Inside a string, FTS5 treats ':', '(', '-', AND, NEAR etc. as plain text.
func FTSMatch(terms []string) string {
	parts := make([]string, len(terms))
	for i, t := range terms {
		parts[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"*`
	}
	return strings.Join(parts, " ")
}

// likeWhere is the no-FTS fallback: every term as a substring.
func likeWhere(terms []string) (string, []any) {
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	conds := make([]string, len(terms))
	args := make([]any, len(terms))
	for i, t := range terms {
		conds[i] = `text LIKE ? ESCAPE '\'`
		args[i] = "%" + esc.Replace(t) + "%"
	}
	return strings.Join(conds, " AND "), args
}

// excerpt returns up to ~2*radius characters of text around the first
// case-insensitive occurrence of term, on one line.
func excerpt(text, term string, radius int) string {
	r := []rune(oneLine(text))
	low := []rune(strings.ToLower(string(r)))
	at := 0
	// Index in runes, not bytes, so the cut never splits a character.
	if i := strings.Index(string(low), strings.ToLower(term)); i >= 0 {
		// Lower-casing can change a rune count in rare scripts; clamp so the
		// slice below can never invert.
		at = min(len(r), len([]rune(string(low)[:i])))
	}
	start, end := max(0, at-radius), min(len(r), at+radius)
	s := string(r[start:end])
	if start > 0 {
		s = "…" + s
	}
	if end < len(r) {
		s += "…"
	}
	return s
}

// oneLine collapses all whitespace runs, so a multi-line prompt fits a row.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
