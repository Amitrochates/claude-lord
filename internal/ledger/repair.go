package ledger

import (
	"os"
	"path/filepath"
	"strings"
)

// RepairWorktreeFlags re-derives is_worktree from the two roots it is a
// function of.
//
// Touch used to copy is_worktree from every caller, so any write that did not
// resolve git (hooks, the transcript enricher, a scan skipping an
// already-resolved row) reset worktree rows to 0. Touch no longer does that,
// but rows written before the fix still carry the clobbered value. The flag is
// pure derived state, so recomputing it is always safe; the WHERE clause keeps
// the steady state a no-op write. Cheap enough to run on every scan, which is
// what makes it a repair rather than a migration.
func (d *DB) RepairWorktreeFlags() (int64, error) {
	const derived = `(COALESCE(worktree_root,'') != '' AND COALESCE(repo_root,'') != ''
	                  AND worktree_root != repo_root)`
	res, err := d.sql.Exec(
		`UPDATE sessions SET is_worktree = ` + derived + ` WHERE is_worktree != ` + derived)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// EndReasonEphemeral marks a session that ran in a throwaway directory.
const EndReasonEphemeral = "ephemeral"

// IgnorePrefixes returns the directories whose sessions are throwaway: test
// fixtures, subagent scratchpads, one-off `cd /tmp && claude` experiments.
//
// CLAUDE_LORD_IGNORE (colon-separated, like $PATH) replaces the default rather
// than extending it, so a user who genuinely works under /tmp can opt out by
// setting it to a path that never matches — or to the empty string, which
// ignores nothing.
func IgnorePrefixes() []string {
	raw, set := os.LookupEnv("CLAUDE_LORD_IGNORE")
	if !set {
		raw = os.TempDir()
	}
	var out []string
	for _, p := range strings.Split(raw, ":") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		out = append(out, filepath.Clean(p))
	}
	return out
}

// IsEphemeral reports whether cwd lies at or under any prefix.
//
// Matching is by path component, not by string: "/tmpfoo" is not under
// "/tmp". A plain HasPrefix would silently swallow real projects whose names
// happen to extend an ignored directory's.
func IsEphemeral(cwd string, prefixes []string) bool {
	if cwd == "" {
		return false
	}
	cwd = filepath.Clean(cwd)
	for _, p := range prefixes {
		if p == "/" || cwd == p || strings.HasPrefix(cwd, strings.TrimSuffix(p, "/")+"/") {
			return true
		}
	}
	return false
}

// MarkEphemeral settles every row whose cwd is under an ignored prefix as
// ended/ephemeral, so they drop out of every user-facing view.
//
// Runs on each scan rather than only at ingest because it is also the repair
// for rows recorded before the rule existed, and because the prefix list is
// configuration — widening CLAUDE_LORD_IGNORE should take effect without a
// rebuild. The match mirrors IsEphemeral in SQL; substr() instead of LIKE so a
// '_' or '%' in a path is never a wildcard.
func (d *DB) MarkEphemeral(prefixes []string) (int64, error) {
	var total int64
	now := NowMS()
	for _, p := range prefixes {
		base := strings.TrimSuffix(p, "/")
		match, args := `1=1`, []any{} // prefix "/" ignores everything
		if base != "" {
			match = `(cwd = ? OR substr(cwd, 1, length(?)) = ?)`
			args = []any{base, base + "/", base + "/"}
		}
		// The state test re-settles a row that some older writer flipped back
		// to live after it was marked; the steady state touches nothing.
		res, err := d.sql.Exec(`
			UPDATE sessions
			   SET state='ended', end_reason=?, status=NULL,
			       ended_at=COALESCE(ended_at, ?)
			 WHERE (state != 'ended' OR COALESCE(end_reason,'') != ?)
			   AND `+match,
			append([]any{EndReasonEphemeral, now, EndReasonEphemeral}, args...)...)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
	}
	return total, nil
}
