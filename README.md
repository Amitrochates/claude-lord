# claude-lord

A durable work ledger and restore flow for parallel Claude Code sessions.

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
go build -o claude-lord . && install -m755 claude-lord ~/.local/bin/
claude-lord backfill      # seed from existing history + transcripts
claude-lord doctor        # verify every assumption about Claude Code's layout
```

Enable the reconciler (already done if you ran the setup):

```bash
systemctl --user enable --now claude-lord-scan.timer
systemctl --user enable claude-lord-shutdown.service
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

**Keys:** `j/k` move · `enter` restore (or toggle a group) · `space` collapse ·
`z` collapse all · `tab` cycle filter · `/` search · `q` quit

## How it works

Three components, one binary.

**Hooks** (`SessionStart`, `Stop`, `SessionEnd`) record session identity as it
happens — one SQLite write, ~20ms, always exit 0. Optional: see below.

**Reconciler** — a 60s systemd user timer. Validates liveness, detects crashes,
and does transcript parsing off the interactive path. This is the *primary*
mechanism, not a fallback: hooks only fire for sessions started after install,
`SessionEnd` cannot fire on SIGKILL, and a session dying between turns produces
no event at all.

**TUI** — repo → session tree with live/parked/crashed badges, age, and the
goal/next-step inline.

### Crash detection

`/proc/sys/kernel/random/boot_id` regenerates on every boot. Ledger rows carry
the boot they were last alive under, so a row that was `live` under a boot that
has now ended — without a clean shutdown — is by definition a reboot victim.

|  | Signal | State |
|---|---|---|
| `/exit` or Ctrl-D | `SessionEnd` fires | `ended` |
| Killed, machine stayed up | registry gone, boot_id unchanged | `ended` (`vanished`) |
| **Force reboot** | `last_boot_alive` ≠ current boot, prior boot not clean | **`crashed`** |
| Clean reboot | as above, prior boot marked clean | `ended` (`shutdown`) |

PID alone is not enough to prove liveness — PID reuse would resurrect dead
sessions — so `/proc/<pid>/stat` field 22 (`procStart`) must also match.

### Performance

Transcripts total ~122MB. The last `ai-title`/`away_summary` sits within ~700
bytes of EOF in 7 of 8 large files, so parsing reads a 64KB tail and walks
records *backwards*, taking the first hit for each field. `(size, mtime_ns)`
watermarks mean unchanged files are never opened at all.

## Optional: hooks

Not required — the 60s reconciler handles crash detection on its own. Hooks add
precision: instant registration and exact `SessionEnd` reasons.

Add to `~/.claude/settings.json` under `"hooks"` (additive — keep any existing
entries; hooks from multiple entries all run):

```json
"SessionStart": [
  { "matcher": "", "hooks": [
    { "type": "command", "command": "/home/shlok/.local/bin/claude-lord hook", "timeout": 5 } ] } ],
"SessionEnd": [
  { "matcher": "", "hooks": [
    { "type": "command", "command": "/home/shlok/.local/bin/claude-lord hook", "timeout": 5 } ] } ]
```

Append to the existing `Stop` array's `hooks` list rather than replacing it.

**Deliberately no `UserPromptSubmit` hook** — that path sits between keystroke
and response, and `history.jsonl` already records every prompt durably.

## Design notes

**The ledger is derived state.** Everything except user-authored fields can be
regenerated from `history.jsonl` + transcripts. That property is what makes
every "Claude Code changed its format" risk survivable.

**All format knowledge lives in `internal/claudefs`.** Nothing else knows a
filename or JSON field name. Parsing is permissive: maps not structs, unknown
record types skipped, malformed trailing lines tolerated (tailing a file being
appended to *will* catch partial writes).

**The project-dir slug is lossy** — both `/` and `.` become `-`, so it cannot be
decoded back to a path. `cwd` always comes from inside a transcript or from
`history.jsonl`.

**Restore uses `syscall.Exec` after `chdir`.** `claude --resume <id>` fails from
any other directory. `exec` avoids an orphan parent holding the pty and bypasses
the zsh `claude` wrapper function.

## Not yet built

- Bulk restore into tmux (N interactive sessions need N ttys; `--print` emits a
  script meanwhile)
- Rename / annotate / archive / kill from the TUI
- FTS5-backed search (currently substring matching)

## Layout

```
main.go            dispatch
tui.go             Bubble Tea picker
cmd_*.go           hook, scan, backfill, restore, doctor
internal/claudefs  ALL Claude Code format knowledge — the blast radius
internal/ledger    SQLite schema, boot tracking, crash detection
internal/repo      git worktree resolution
phase0/cl          throwaway zsh+fzf picker; delete once this is trusted
```
