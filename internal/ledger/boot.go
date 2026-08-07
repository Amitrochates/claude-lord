package ledger

import (
	"bufio"
	"database/sql"
	"fmt"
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

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "btime ") {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSpace(line[6:]), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse btime: %w", err)
		}
		return v, nil
	}
	return 0, fmt.Errorf("btime not found in /proc/stat")
}

// EnsureBoot records the current boot and, on first observation of a new boot,
// settles every session left over from the previous one.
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
	now := NowMS()

	tx, err := d.sql.Begin()
	if err != nil {
		return boot, 0, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(
		`INSERT OR IGNORE INTO boots(boot_id, booted_at, first_seen, last_seen)
		 VALUES(?,?,?,?)`,
		boot.ID, boot.BootedAt, now, now)
	if err != nil {
		return boot, 0, fmt.Errorf("record boot: %w", err)
	}
	inserted, _ := res.RowsAffected()

	if inserted == 0 {
		// Already-known boot: just heartbeat.
		if _, err := tx.Exec(`UPDATE boots SET last_seen=? WHERE boot_id=?`, now, boot.ID); err != nil {
			return boot, 0, err
		}
		return boot, 0, tx.Commit()
	}

	// First sighting of this boot. Settle the previous one.
	var prevID string
	var prevClean int
	var prevLastSeen sql.NullInt64
	err = tx.QueryRow(
		`SELECT boot_id, ended_cleanly, last_seen FROM boots
		 WHERE boot_id != ? ORDER BY first_seen DESC LIMIT 1`, boot.ID,
	).Scan(&prevID, &prevClean, &prevLastSeen)
	if err == sql.ErrNoRows {
		// Nothing before this — first run of the tool.
		return boot, 0, tx.Commit()
	}
	if err != nil {
		return boot, 0, fmt.Errorf("find previous boot: %w", err)
	}

	endedAt := now
	if prevLastSeen.Valid {
		endedAt = prevLastSeen.Int64
	}

	state, reason := "crashed", "crash"
	if prevClean == 1 {
		// A shutdown unit recorded a clean stop, so these were not victims.
		state, reason = "ended", "shutdown"
	}

	res, err = tx.Exec(
		`UPDATE sessions
		    SET state=?, end_reason=?, ended_at=?, status=NULL
		  WHERE last_boot_alive=? AND state IN ('live','parked')`,
		state, reason, endedAt, prevID)
	if err != nil {
		return boot, 0, fmt.Errorf("settle previous boot: %w", err)
	}
	n, _ := res.RowsAffected()

	if n > 0 {
		if _, err := tx.Exec(
			`INSERT INTO events(session_id, boot_id, ts, kind, detail)
			 SELECT session_id, ?, ?, ?, ?
			   FROM sessions WHERE last_boot_alive=? AND state=?`,
			boot.ID, now, "boot_settled",
			fmt.Sprintf("previous boot %s -> %s", prevID, state),
			prevID, state); err != nil {
			return boot, 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return boot, 0, err
	}
	if state == "crashed" {
		return boot, n, nil
	}
	return boot, 0, nil
}

// MarkCleanShutdown is invoked by a systemd unit ordered Before=shutdown.target.
// Without it, a deliberate reboot is indistinguishable from a crash and
// everything shows as crashed — which is the safe failure direction, so this
// is polish rather than a requirement.
func (d *DB) MarkCleanShutdown() error {
	boot, err := ReadBoot()
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(`UPDATE boots SET ended_cleanly=1, last_seen=? WHERE boot_id=?`,
		NowMS(), boot.ID)
	return err
}
