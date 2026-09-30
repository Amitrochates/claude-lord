# claude-lord

A durable work ledger and restore flow for parallel Claude Code sessions.

Linux only — crash detection is built on `boot_id`, which has no portable
equivalent.

## The problem

Claude Code's live session registry (`~/.claude/sessions/<PID>.json`) holds one
file per *running* process and deletes it when the process dies. A force reboot
therefore destroys the record of what was open. Transcripts survive, but nothing
says which sessions to restore — so recovery means guessing from memory and
`cd`-ing into directories one at a time.

Sessions also drift: parked for days across repos and worktrees until whole
features fall out of your head.

`claude-lord` keeps the record that Claude Code forgets.

## Install

```bash
git clone https://github.com/Amitrochates/claude-lord
cd claude-lord && ./install.sh
```

That builds the binary into `~/.local/bin`, seeds the ledger from your existing
history, installs the systemd user units, and runs a self-check. Everything is
user-scoped — no root, no system-wide files.

Manually, if you prefer:

```bash
go build -o claude-lord . && install -m755 claude-lord ~/.local/bin/
claude-lord backfill      # seed from existing history + transcripts
claude-lord doctor        # verify every assumption about Claude Code's layout
install -m644 systemd/claude-lord-*.{service,timer} ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now claude-lord-scan.timer
systemctl --user enable --now claude-lord-shutdown.service
```

## Use

```
claude-lord                       interactive picker, grouped by repo
claude-lord ui crashed            open pre-filtered to reboot victims
claude-lord restore --last-crash  list sessions lost to the last reboot
claude-lord restore 3             cd + resume entry 3
claude-lord restore --last-crash --print > restore.sh
claude-lord list [state]          non-interactive listing
claude-lord scan                  reconcile now (the timer does this every 60s)
claude-lord doctor                self-check
```

**Keys:** `j/k` move · `enter` restore in a new window (or toggle a group) ·
`r` restore in this terminal · `space` collapse · `z` collapse all ·
`tab` cycle filter · `/` search · `q` quit

Groups holding live or crashed work open by default; pure history stays
collapsed.

`enter` opens each session in its own window and leaves the picker running, so
one launch can restore several sessions. Inside tmux or Zellij that is a new
window there; otherwise it is a new OS window from your terminal emulator
(kitty, ghostty, wezterm, alacritty, foot, gnome-terminal, ptyxis, kgx, konsole,
tilix, xfce4-terminal, terminator, urxvt, xterm, st, or whatever
`x-terminal-emulator` points at). Set `CLAUDE_LORD_TERMINAL` to override. Over a
bare SSH session with no multiplexer there is no window to open — `r` hands this
terminal over instead.

## How it works

Three components, one binary.

**Reconciler** — a 60s systemd user timer. Validates liveness, detects crashes,
and parses transcripts off the interactive path. This is the *primary*
mechanism, not a fallback: hooks only fire for sessions started after install,
`SessionEnd` cannot fire on `SIGKILL`, and a session dying between turns
produces no event at all.

**Hooks** (`SessionStart`, `Stop`, `SessionEnd`) record session identity as it
happens — one SQLite write, always exit 0. Optional; see below.

**TUI** — repo → session tree with live/parked/crashed badges, age, and the
goal/next-step inline.

### Crash detection

`/proc/sys/kernel/random/boot_id` regenerates on every boot. Ledger rows carry
the boot they were last alive under, so a row that was `live` under a boot that
has since ended — with no clean shutdown recorded — is by definition a reboot
victim.

|  | Signal | State |
|---|---|---|
| `/exit` or Ctrl-D | `SessionEnd` fires | `ended` |
| Killed, machine stayed up | registry gone, `boot_id` unchanged | `ended` (`vanished`) |
| **Force reboot** | `last_boot_alive` ≠ current boot, prior boot not clean | **`crashed`** |
| Clean reboot | as above, prior boot marked clean | `ended` (`shutdown`) |
| Crashed, then resumed | a prompt in the transcript after the crash | `ended` (`resumed`) |
| Throwaway cwd | cwd under a `CLAUDE_LORD_IGNORE` prefix | `ended` (`ephemeral`) |

Every scan settles rows of *any* earlier boot, not just the one before — the
verdict must not depend on wall-clock ordering, because on a machine whose RTC
is wrong at power-on the first timestamps of a boot can be months off.

Without the shutdown unit installed, a deliberate reboot is indistinguishable
from a crash and shows as `crashed`. That's the safe failure direction:
over-offering restore beats silently dropping work.

The shutdown unit records the clean stop in `ExecStop`, which the user manager
runs as it tears down. It also tears down at a plain logout, so the unit's
`ExecStart` revokes the mark when the manager comes back under the same boot —
otherwise one logout would make a later force reboot look clean. After
upgrading, reinstall it (the binary first, so `unmark-clean-shutdown` exists):

```bash
install -m755 claude-lord ~/.local/bin/
install -m644 systemd/claude-lord-shutdown.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now claude-lord-shutdown.service
```

PID alone cannot prove liveness — PID reuse would resurrect dead sessions — so
`/proc/<pid>/stat` field 22 (`procStart`) must also match the recorded value.

### Performance

Transcript corpora reach hundreds of megabytes, so full parsing on launch is
off the table. The last `ai-title`/`away_summary` sits within ~1KB of EOF in the
overwhelming majority of files, so parsing reads a 64KB tail and walks records
*backwards*, taking the first hit for each field. `(size, mtime_ns)` watermarks
mean unchanged files are never opened at all.

## Optional: hooks

Not required — the reconciler handles crash detection on its own. Hooks add
precision: instant registration and exact `SessionEnd` reasons.

Add to `~/.claude/settings.json` under `"hooks"`. This is **additive**: hooks
from multiple entries all run, so keep anything already there.

```json
"SessionStart": [
  { "matcher": "", "hooks": [
    { "type": "command", "command": "claude-lord hook", "timeout": 5 } ] } ],
"SessionEnd": [
  { "matcher": "", "hooks": [
    { "type": "command", "command": "claude-lord hook", "timeout": 5 } ] } ]
```

Append to the existing `Stop` array's inner `hooks` list rather than replacing
it. If your hooks run with a minimal `PATH`, use the absolute path to the
binary.

**Deliberately no `UserPromptSubmit` hook** — that path sits between keystroke
and response, and `history.jsonl` already records every prompt durably.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `CLAUDE_DIR` | `~/.claude` | Claude Code's state directory |
| `CLAUDE_BIN` | `~/.local/bin/claude`, else `$PATH` | Binary to exec on restore |
| `CLAUDE_LORD_DB` | `~/.local/state/claude-lord/ledger.db` | Ledger location |
| `CLAUDE_LORD_IGNORE` | `os.TempDir()` (`$TMPDIR`, else `/tmp`) | Colon-separated path prefixes whose sessions are throwaway (test fixtures, scratchpads): recorded as `ended`/`ephemeral`, never shown as live or crashed. Replaces the default; set it empty to ignore nothing |
| `CLAUDE_LORD_TERMINAL` | the emulator you are running under, else the first one found | Terminal to open restored sessions in |

## Design notes

**The ledger is derived state.** Everything except user-authored fields can be
regenerated from `history.jsonl` + transcripts. That property is what makes
every "Claude Code changed its format" risk survivable.

**All format knowledge lives in `internal/claudefs`.** Nothing else knows a
filename or JSON field name, so a format change has one blast radius. Parsing is
permissive: maps not structs, unknown record types skipped, malformed trailing
lines tolerated (tailing a file being appended to *will* catch partial writes).
`claude-lord doctor` asserts each assumption and names which one broke.

**The project-dir slug is lossy** — both `/` and `.` become `-`, so it cannot be
decoded back to a path. `cwd` always comes from inside a transcript or from
`history.jsonl`.

**Restore uses `syscall.Exec` after `chdir`.** `claude --resume <id>` fails from
any other directory. `exec` avoids an orphan parent holding the pty, and
bypasses any shell function or alias shadowing `claude`. From the picker the
same command instead goes to a new window (`spawn.go`), detached with `setsid`
so closing the picker cannot take a restored session down with it — a resumed
session owns a whole tty, so exec'ing in place would end the picker after one
restore.

**SQLite in WAL mode.** The ledger is mutable (rename, annotate, archive) and
written concurrently by several hooks at once; JSONL handles the second but not
the first, a directory of JSON files the reverse.

**Worktrees resolve via git**, not by matching a path convention —
`rev-parse --path-format=absolute --git-common-dir` handles bare repos and
custom `$GIT_DIR` correctly.

## Not yet built

- Bulk restore (one keypress for a whole crash set — today each is its own
  `enter`; `--print` emits a script meanwhile)
- Rename / annotate / archive / kill from the TUI
- FTS5-backed search (currently substring matching)

## Layout

```
main.go            dispatch
tui.go             Bubble Tea picker
spawn.go           opening a restored session in its own window
cmd_*.go           hook, scan, backfill, restore, doctor
internal/claudefs  ALL Claude Code format knowledge — the blast radius
internal/ledger    SQLite schema, boot tracking, crash detection
internal/repo      git worktree resolution
systemd/           user units for the reconciler
phase0/cl          standalone zsh+fzf picker; no ledger, no install
```
