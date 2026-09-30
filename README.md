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
claude-lord ui crashed            open pre-filtered (crashed|live|parked|ended|done|archived)
claude-lord restore --last-crash  list sessions lost to the last reboot
claude-lord restore 3             cd + resume entry 3 of that list
claude-lord restore 2bf9c1e0      cd + resume by id (any unique prefix, any session)
claude-lord restore --last-crash --print > restore.sh
claude-lord list [query...]       non-interactive listing (--json, --all, --limit N)
claude-lord search <text>         which session was that prompt in? (--json)
claude-lord show <id>             everything known about one session (--json)
claude-lord rename <id> <title>   name a session ("" restores the AI title)
claude-lord note <id> <text>      set its note (- reads stdin, no text clears)
claude-lord done|undone <id>...   mark finished, or not
claude-lord archive|unarchive <id>...
claude-lord scan                  reconcile now (the timer does this every 60s)
claude-lord busy <path> [--json]  live sessions at or below a path; exit 1 if any
claude-lord doctor                self-check
```

`<id>` is any unique prefix of a session id — the eight characters `list` and
`search` print are enough, and the picker's detail pane shows the full id. An ambiguous prefix is an error, never a guess.

`list --json` prints every session field in snake_case plus `display_title`,
`resume_cmd` and `age_seconds`, with no row cap. Plain `list` shows 60 rows and
says when it cut the list short. Both hide done and archived sessions unless
the query asks for them or `--all` is given.

### Keys

| Key | |
|---|---|
| `j`/`k`, `g`/`G`, `pgup`/`pgdn` | move |
| `enter` | resume in a new window (on a group header: toggle it) |
| `r` | resume in this terminal (quits the picker) |
| `space` `h` `l` · `z` | collapse/expand the group · collapse all |
| `/` | search (query language below) |
| `tab` | filter: active → crashed → live → parked → ended → done → archived |
| `s` | sort: last active → first seen → title → state |
| `v` | group: repo → feature → flat |
| `R` · `n` | rename · edit note, inline |
| `m` | mark the row; `a` and `d` then act on every marked row |
| `d` · `a` | toggle done · toggle archived |
| `A` | archive everything the current filter and search match (asks first) |
| `o` · `y` · `c` | open the PR · copy the resume command · open a shell there |
| `L` | append a line to the session's task log (see Configuration) |
| `?` · `esc` · `q` | all keys · clear marks, then search, then quit · quit |

The default filter, *active*, is everything not marked done or archived —
ended sessions included, since that is where most parked work rests. The list
re-reads the ledger every 5s, so live/crashed badges stay current without a
relaunch. Rows carry the PR state (`PR●` open, `PR◐` draft, `PR✓` merged,
`PR✗` closed, `PR·` not yet checked); the detail pane adds the review state,
feature/task, notes, full id and first/last-seen times.

To put away a week of shipped work: `/pr:merged`, `enter`, `A`, `y`.

Groups holding live or crashed work open by default; pure history stays
collapsed.

### Query language

Typed after `/` in the picker, or as arguments to `list`. Tokens are
AND-combined and case-insensitive; nothing is ever a parse error.

| Token | Matches |
|---|---|
| `word`, `"a phrase"` | title, goal, last message, branch, cwd, notes, id, feature, task — **or any prompt ever typed in the session** (from `history.jsonl`) |
| `-token` | negates any token |
| `repo:api` | repo (or directory) name contains `api` |
| `branch:` `feature:` `task:` | field contains the value |
| `id:2bf9` | session id starts with the value |
| `state:live` | `live` `crashed` `parked` `ended` `done` `archived` |
| `pr:merged` | `any` `none` `open` `merged` `closed` `draft` `approved` `changes` `review` |
| `age:<3d`, `age:>2w` | last active within / before (`h`, `d`, `w`; bare number = days) |
| `is:worktree` | also `missing` (cwd gone), `noted`, `done`, `archived` |

A session found only through its prompt history shows the matching prompt on
its row (`» …`) instead of its last message.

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

**TUI** — repo (or feature) → session tree with live/parked/crashed and PR
badges, age, and the goal/next-step inline; curation and search in place.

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

`restore --last-crash` offers the victims of the most recent unclean boot
only; leftovers of older crashes stay `crashed` and are listed by
`claude-lord list crashed` and the picker's crashed filter until resumed or
put away.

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
| `CLAUDE_LORD_GH` | on | `0` turns off PR status refresh (no `gh` calls at all) |
| `CLAUDE_LORD_GH_BIN` | `gh` on `$PATH` | GitHub CLI used for PR status |
| `CLAUDE_LORD_WORKSPACES` | unset (feature mapping off) | Colon-separated workspace roots; see [Integrating with a workspace tool](#integrating-with-a-workspace-tool) |
| `CLAUDE_LORD_WORKSPACE_MARKER` | `.sesh` | Name of the optional `key=value` file inside each workspace |
| `CLAUDE_LORD_TASK_CMD` | unset | Shell template run for the selected session's task; `{task}` stands for the task id. The first 6 lines of stdout show under a "task" heading in the detail pane. 2s timeout, cached per task. |
| `CLAUDE_LORD_TASK_LOG_CMD` | unset | Shell template run by `L`, with `{task}` and `{msg}` (the line you type) |
| `BROWSER` | `xdg-open` | What `o` opens PR links with |

The task commands are how the picker talks to whatever tracks your work
without knowing anything about it — for example
`CLAUDE_LORD_TASK_CMD='mytasks show {task} --brief'`. Sessions get their task
id from the workspace mapping; with neither variable set, nothing runs.

Placeholders are never pasted into the command as text: each becomes a
reference to an environment variable (`$CLAUDE_LORD_TASK`, `$CLAUDE_LORD_MSG`)
holding the value, so nothing you type can run as shell code. Write them bare
or in double quotes (`log {task} "{msg}"` and `"note: {msg}"` both work);
inside a longer single-quoted string they stay literal.

`y` copies with `wl-copy`, `xclip` or `xsel`, and falls back to an OSC 52
escape (which most terminals, and tmux with `set-clipboard on`, turn into a
clipboard write — including over SSH).

**The scan runs under systemd, not your shell.** Variables exported in
`.zshrc` never reach it. Set them for the timer with a drop-in:

```bash
systemctl --user edit claude-lord-scan.service
```
```ini
[Service]
Environment=CLAUDE_LORD_WORKSPACES=%h/workspaces
# Only if gh is not in /usr/bin or /usr/local/bin:
Environment=CLAUDE_LORD_GH_BIN=%h/.local/bin/gh
# Only if gh cannot reach its keyring from the service (see PR status):
EnvironmentFile=-%h/.config/claude-lord/env
```

The interactive commands (`claude-lord`, `restore`) read the same variables
from your shell, so export `CLAUDE_LORD_WORKSPACES` there too.

## PR status

Transcripts record the PR a session opened. Each scan asks `gh pr view` about
at most 8 of them (10s each, 20s in total), longest-unchecked first, so a big
backlog is worked through over successive scans rather than all at once. An
open PR is rechecked at most every 10 minutes; `MERGED` and `CLOSED` are final
and never asked about again. The result — state, review decision, draft — is
stored per session.

Failure never costs more than a stale badge. If `gh` is missing, logged out,
or cannot read its token, the scan stops asking for that run, says so under
`scan -v`, and records a `gh_error` event at most once an hour, which
`claude-lord doctor` shows. A PR `gh` cannot answer for (no access, deleted
repo, not GitHub) is stamped as checked so it stops holding up the rest.

`gh` keeps its token in the desktop keyring by default. The systemd user
service can reach it while you are logged in to a desktop session (the user
manager exports `DBUS_SESSION_BUS_ADDRESS`), but not on a headless machine or
before first login — `claude-lord doctor` will then report scan-time
`gh_error`s. Fix that by giving the service a token of its own, never by
putting one in the unit file:

```bash
mkdir -p ~/.config/claude-lord && install -m600 /dev/null ~/.config/claude-lord/env
echo "GH_TOKEN=$(gh auth token)" > ~/.config/claude-lord/env
```

and the `EnvironmentFile=` line from the drop-in above.

## Restoring a session whose directory is gone

A worktree is usually deleted once its PR merges, and sometimes recreated
later to address review — at the same path or a new one. When a session's
recorded cwd no longer exists, `restore`, the picker and `--print` choose a
stand-in and say which (the `resume_cmd` of `show` and `list --json` uses it
too):

1. **A recreated worktree.** If a workspace currently maps the session's
   feature and one of its members is a checkout of the same repository, the
   session resumes there — in the same subdirectory it was in, if that exists.
2. **The main checkout,** for a worktree session with nothing better, with a
   warning: the conversation comes back but the files on disk are not its
   branch.

Otherwise restore refuses and prints the `git worktree add` that would bring
the directory back.

Resuming from a different directory relies on Claude Code ≥ 2.1.223, whose
`claude --resume <id>` searches the current project and its worktrees and then
every other project, resolving when exactly one holds the transcript. Older
versions search only the current repository's worktrees, which still covers
both cases above as long as the stand-in belongs to the same repository.

## Integrating with a workspace tool

Tools that create one worktree per feature (often several repositories per
feature) can tell claude-lord which feature each session belongs to, and ask
it before deleting anything. The contract is a directory layout plus one
command — nothing to link against.

**Declare workspaces.** Point `CLAUDE_LORD_WORKSPACES` at one or more roots.
Every subdirectory of a root is a workspace:

```
<root>/<feature>/            directory name is the feature, unless the marker says otherwise
<root>/<feature>/<member>    symlink -> a worktree or checkout (any name, any number)
<root>/<feature>/<marker>    optional; key=value lines. feature= and task= are read,
                             everything else is ignored
```

On every scan, each session whose cwd (symlinks resolved on both sides) is a
member directory, below one, or the workspace directory itself gets that
feature and task. Nothing is ever unlinked: when the workspace is removed the
sessions keep their feature, so finished work stays findable by it. A dangling
member symlink still maps the path it points at.

**Check before deleting.** Before removing a worktree, run

```bash
claude-lord busy <path>          # or --json
```

Exit 0: nothing is running there. Exit 1: sessions are live at or below
`<path>` and are listed. Exit 2: error. Liveness is read from Claude Code's
own registry and verified against `/proc` at call time, so a session started a
second ago counts and one that just died does not — unlike the ledger, which
can lag by a scan. Symlinks directly inside `<path>` are followed, so passing a
workspace directory checks every worktree it links.

**Example: sesh**, a personal workspace tool (not required), is what this was
built against, and needs only configuration:

```
~/work/workspaces/2h-check/.sesh     feature=2h-check
                                     task=T-038
                                     member=node:/src/bcp:staging     (ignored)
~/work/workspaces/2h-check/node   -> /src/bcp/.claude/worktrees/2h-check
~/work/workspaces/2h-check/orch   -> /src/orch/.claude/worktrees/2h-check
```

```bash
CLAUDE_LORD_WORKSPACES=~/work/workspaces   # marker defaults to .sesh
# in the tool's remove path:
claude-lord busy "$workspace_dir" || { echo "sessions still running"; exit 1; }
```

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

**Restore uses `syscall.Exec` after `chdir`** to the recorded cwd — where the
session's files are, and the only directory older Claude Code versions would
resume from (see above for when it is gone). `exec` avoids an orphan parent holding the pty, and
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
- Kill a live session from the TUI

## Layout

```
main.go            dispatch
tui*.go            Bubble Tea picker: model, update, view, actions
spawn.go           opening a restored session (or a shell) in its own window
restore_dir.go     where to resume when the recorded cwd is gone
cmd_*.go           hook, scan, backfill, restore, busy, doctor, list/search/show,
                   curation
internal/claudefs  ALL Claude Code format knowledge — the blast radius
internal/ledger    SQLite schema, boot tracking, crash detection
internal/query     the filter language shared by the picker and `list`
internal/repo      git worktree resolution
internal/gh        PR status via the GitHub CLI
internal/workspace workspace-directory contract → feature/task
systemd/           user units for the reconciler
phase0/cl          standalone zsh+fzf picker; no ledger, no install
```
