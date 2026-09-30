package ledger

import (
	"bufio"
	"database/sql"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// BootInfo identifies the current boot of the machine.
type BootInfo struct {
	ID       string // /proc/sys/kernel/random/boot_id, regenerated every boot
	BootedAt int64  // /proc/stat btime, unix seconds
}

// ReadBoot reads the current boot identity from /proc.
//
// Linux-only. Crash detection is built on boot_id, which has no portable
// equivalent — macOS and BSD would need a different mechanism (kern.boottime
// gives a boot timestamp but no per-boot identity), so fail loudly rather than
// silently degrading to "nothing ever crashed".
func ReadBoot() (BootInfo, error) {
	if runtime.GOOS != "linux" {
		return BootInfo{}, fmt.Errorf(
			"claude-lord requires Linux: crash detection reads /proc/sys/kernel/random/boot_id (running on %s)",
			runtime.GOOS)
	}
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return BootInfo{}, fmt.Errorf("read boot_id: %w", err)
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		return BootInfo{}, fmt.Errorf("empty boot_id")
	}

	bt, err := readBtime()
	if err != nil {
		return BootInfo{}, err
	}
	return BootInfo{ID: id, BootedAt: bt}, nil
}

func readBtime() (int64, error) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, fmt.Errorf("open /proc/stat: %w", err)
	}
	defer f.Close()
	return parseBtime(f)
}

// parseBtime extracts the btime line from /proc/stat content.
//
// btime is NOT a stable fact about the boot: the kernel derives it as
// wall-clock minus uptime at read time, so it inherits every error in the wall
// clock. On a machine whose RTC is wrong at power-on, the first reads after
// boot report the stale clock (two boots here recorded the identical, months
// early 2026-04-15 18:32:52) and the value only becomes right once NTP steps
// the clock. EnsureBoot therefore treats the stored value as correctable.
func parseBtime(r io.Reader) (int64, error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 || f[0] != "btime" {
			continue
		}
		v, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse btime: %w", err)
		}
		if v <= 0 {
			return 0, fmt.Errorf("implausible btime %d", v)
		}
		return v, nil
	}
	if err := sc.Err(); err != nil {
		return 0, fmt.Errorf("read /proc/stat: %w", err)
	}
	return 0, fmt.Errorf("btime not found in /proc/stat")
}

// EnsureBoot records the current boot and, on first observation of a new boot,
// settles every session left over from earlier ones.
//
// This is THE mechanism that closes the central gap. Claude Code's live
// registry (~/.claude/sessions/<PID>.json) deletes entries when a process
// dies, so after a force reboot nothing on disk records what was running.
// But ledger rows still carry the previous boot_id — and a row that was 'live'
// under a boot that has now ended, without ever receiving a SessionEnd, is by
// definition a session the reboot killed.
//
// Safe to call concurrently from many hooks: the boots row is inserted with
// OR IGNORE inside a transaction, and only the writer that actually inserted
// performs the settle pass.
//
// Returns the number of sessions newly marked crashed (0 in the common case).
func (d *DB) EnsureBoot() (BootInfo, int64, error) {
	boot, err := ReadBoot()
	if err != nil {
		return BootInfo{}, 0, err
	}
	n, err := d.ensureBoot(boot, NowMS())
	return boot, n, err
}

// ensureBoot is EnsureBoot with the machine's identity injected, so the
// settle logic can be exercised against boots that never happened.
func (d *DB) ensureBoot(boot BootInfo, now int64) (int64, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(
		`INSERT OR IGNORE INTO boots(boot_id, booted_at, first_seen, last_seen)
		 VALUES(?,?,?,?)`,
		boot.ID, boot.BootedAt, now, now)
	if err != nil {
		return 0, fmt.Errorf("record boot: %w", err)
	}
	inserted, _ := res.RowsAffected()

	if inserted == 0 {
		// Already-known boot: heartbeat, and correct a booted_at recorded under
		// a wrong wall clock. A boot cannot start before an earlier boot's last
		// heartbeat, so a stored value that does is provably stale; the fresh
		// value replaces it only once it is itself plausible, i.e. once NTP has
		// fixed the clock. Deliberately not "always overwrite": btime also
		// drifts after suspend, and a plausible first reading beats that.
		if _, err := tx.Exec(`
			UPDATE boots SET last_seen = ?3,
			       booted_at = CASE
			         WHEN booted_at*1000 < (SELECT COALESCE(MAX(last_seen),0) FROM boots WHERE boot_id != ?1)
			          AND ?2*1000   >= (SELECT COALESCE(MAX(last_seen),0) FROM boots WHERE boot_id != ?1)
			         THEN ?2 ELSE booted_at END
			 WHERE boot_id = ?1`,
			boot.ID, boot.BootedAt, now); err != nil {
			return 0, err
		}
		return 0, tx.Commit()
	}

	// First sighting of this boot. Settle everything left over from before it.
	n, err := settleStale(tx, boot.ID, now)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// SettleStaleBoots applies the reboot verdict to any live/parked row still
// attributed to a boot other than the current one.
//
// EnsureBoot already does this on the first sighting of a boot; the scan runs
// it again every tick because the first-sighting pass is a single chance. The
// old implementation settled only "the previous boot", chosen by first_seen —
// a wall-clock value, and the RTC on this class of machine is wrong at
// power-on. Boots recorded under a months-early clock sorted as ancient, the
// wrong boot was picked as "previous", and their sessions stayed 'live'
// forever. Settling every non-current boot needs no ordering at all, and
// re-running it is an idempotent no-op once nothing is left over.
func (d *DB) SettleStaleBoots(currentID string) (int64, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n, err := settleStale(tx, currentID, NowMS())
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// settleStale marks leftovers of ended boots crashed, or ended/shutdown when
// their boot recorded a clean stop. Returns the number marked crashed.
func settleStale(tx *sql.Tx, currentID string, now int64) (int64, error) {
	rows, err := tx.Query(`
		SELECT s.session_id, s.last_boot_alive,
		       COALESCE(b.ended_cleanly, 0), COALESCE(b.last_seen, ?)
		  FROM sessions s LEFT JOIN boots b ON b.boot_id = s.last_boot_alive
		 WHERE s.state IN ('live','parked')
		   AND s.last_boot_alive IS NOT NULL AND s.last_boot_alive != ?`,
		now, currentID)
	if err != nil {
		return 0, fmt.Errorf("find stale sessions: %w", err)
	}
	type stale struct {
		id, boot string
		clean    int
		endedAt  int64
	}
	var list []stale
	for rows.Next() {
		var s stale
		if err := rows.Scan(&s.id, &s.boot, &s.clean, &s.endedAt); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var crashed int64
	for _, s := range list {
		// ended_at is the dead boot's last heartbeat: the latest moment the
		// session is known to have been alive.
		state, reason := "crashed", "crash"
		if s.clean == 1 {
			// A shutdown unit recorded a clean stop, so these were not victims.
			state, reason = "ended", "shutdown"
		} else {
			crashed++
		}
		if _, err := tx.Exec(
			`UPDATE sessions SET state=?, end_reason=?, ended_at=?, status=NULL
			  WHERE session_id=?`, state, reason, s.endedAt, s.id); err != nil {
			return 0, fmt.Errorf("settle %s: %w", s.id, err)
		}
		if _, err := tx.Exec(
			`INSERT INTO events(session_id, boot_id, ts, kind, detail) VALUES(?,?,?,?,?)`,
			s.id, currentID, now, "boot_settled",
			fmt.Sprintf("previous boot %s -> %s", s.boot, state)); err != nil {
			return 0, err
		}
	}
	return crashed, nil
}

// MarkCleanShutdown is the ExecStop of a user unit, so it runs whenever the
// user manager stops — at shutdown, but ALSO at a plain logout. That is why
// UnmarkCleanShutdown exists: the same unit's ExecStart revokes the mark when
// the manager comes back up under the same boot. Without it, one logout early
// in a boot would label a later force reboot as a clean shutdown and hide
// every victim — the unsafe failure direction.
//
// Without the unit at all, a deliberate reboot is indistinguishable from a
// crash and everything shows as crashed — the safe direction, so this is
// polish rather than a requirement.
func (d *DB) MarkCleanShutdown() error {
	return d.setCleanShutdown(1)
}

// UnmarkCleanShutdown revokes MarkCleanShutdown for the current boot: the
// user manager restarted, so the boot did not end.
func (d *DB) UnmarkCleanShutdown() error {
	return d.setCleanShutdown(0)
}

func (d *DB) setCleanShutdown(v int) error {
	boot, err := ReadBoot()
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(`UPDATE boots SET ended_cleanly=?, last_seen=? WHERE boot_id=?`,
		v, NowMS(), boot.ID)
	return err
}
