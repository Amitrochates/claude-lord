package ledger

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
