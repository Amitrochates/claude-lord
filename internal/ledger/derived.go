package ledger

import "fmt"

// Derived-field setters, for integrations that learn facts about a session
// from somewhere other than Claude Code's own files (GitHub, the workspace
// tool). Like everything outside user_data, these are rebuildable: losing them
// costs one refresh, so they log no events — a refresher that runs every few
// minutes would otherwise bury the user's own actions in the audit trail.

// SetPR records GitHub's view of the PR attached to session id. Every session
// carrying the same pr_url is updated with it (see SetPRByURL); a session with
// no pr_url is updated alone.
func (d *DB) SetPR(id string, state, review string, draft bool, checkedAt int64) error {
	var url string
	if err := d.sql.QueryRow(
		`SELECT COALESCE(pr_url,'') FROM sessions WHERE session_id = ?`, id).Scan(&url); err != nil {
		return fmt.Errorf("set pr %s: %w", id, err)
	}
	if url != "" {
		return d.SetPRByURL(url, state, review, draft, checkedAt)
	}
	_, err := d.sql.Exec(`
		UPDATE sessions SET pr_state=?, pr_review=?, pr_draft=?, pr_checked_at=?
		 WHERE session_id=?`,
		state, review, boolInt(draft), checkedAt, id)
	return err
}

// SetPRByURL records GitHub's view of one PR on every session that links it.
//
// Keyed by URL rather than session because that is the unit GitHub answers
// for: several sessions (a fix-up, a review pass) routinely share one PR, and
// updating them separately would let them disagree about whether it merged.
func (d *DB) SetPRByURL(url string, state, review string, draft bool, checkedAt int64) error {
	_, err := d.sql.Exec(`
		UPDATE sessions SET pr_state=?, pr_review=?, pr_draft=?, pr_checked_at=?
		 WHERE pr_url=?`,
		state, review, boolInt(draft), checkedAt, url)
	if err != nil {
		return fmt.Errorf("set pr %s: %w", url, err)
	}
	return nil
}

// DistinctOpenPRURLs lists PR URLs worth asking GitHub about: not known to be
// terminal (MERGED/CLOSED never change again) and not checked since
// staleBefore (unix ms). Most recently active first, so a rate-limited
// refresher spends its budget on the work the user is looking at.
func (d *DB) DistinctOpenPRURLs(staleBefore int64) ([]string, error) {
	rows, err := d.sql.Query(`
		SELECT pr_url FROM sessions
		 WHERE COALESCE(pr_url,'') != ''
		   AND COALESCE(pr_state,'') NOT IN ('MERGED','CLOSED')
		   AND (pr_checked_at IS NULL OR pr_checked_at < ?)
		 GROUP BY pr_url
		 ORDER BY MAX(last_seen) DESC`, staleBefore)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SetFeature links one session to a workspace feature and task. "" clears.
func (d *DB) SetFeature(id, feature, task string) error {
	return setFeature(d.sql, id, feature, task)
}

// SetFeatures applies many links (session id -> {feature, task}) in one
// transaction: a refresher rewriting a few hundred rows should cost one fsync,
// and a reader should never see half of a refresh.
func (d *DB) SetFeatures(m map[string][2]string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for id, ft := range m {
		if err := setFeature(tx, id, ft[0], ft[1]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func setFeature(ex execer, id, feature, task string) error {
	_, err := ex.Exec(`UPDATE sessions SET feature=?, task=? WHERE session_id=?`,
		nullIfEmpty(feature), nullIfEmpty(task), id)
	if err != nil {
		return fmt.Errorf("set feature %s: %w", id, err)
	}
	return nil
}
