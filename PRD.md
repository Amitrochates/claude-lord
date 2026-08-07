# claude-lord — Product Requirements Document

**Status:** Draft for approval
**Author:** Shlok (with Claude)
**Date:** 2026-08-04
**One-liner:** A durable work ledger and restore flow for parallel Claude Code sessions.

---

## 1. Problem

I run 5–7 Claude Code sessions in parallel across multiple repos and git worktrees. I lose track of them in two distinct ways:

**Failure mode A — the hard loss (crash).**
A force reboot kills every session at once. Claude Code's live session registry (`~/.claude/sessions/<PID>.json`) contains one file per *running* process and deletes them when the process dies. So the moment the machine goes down, **the record of which sessions were open ceases to exist.** The transcripts survive; the list of what to restore does not. Recovery today means guessing from memory, `cd`-ing into directories one at a time, and running `claude --resume` to browse a picker.

**Failure mode B — the slow loss (drift).**
Sessions sit parked for days. Observed directly on 2026-08-03: seven live sessions, five of which had been idle for 1–2 days straight (`backend-agentic-experiment` 2d18h, `live-indicator` 1d23h, `work` 1d20h, a second agentic-experiment 1d18h, `backend-customer-platform` 1d16h). Each was a separate in-flight feature. There is no single place to see them, so entire threads of work fall out of my head.

**Why existing tooling doesn't solve it.**
`claude --resume` is a per-directory TUI picker — it requires already knowing which directory to be in. `claude agents --json` lists *live* sessions only, with no historical enumeration. Neither survives a reboot. There is no first-party cross-project session history interface, so this tool is not duplicating one.

**Cost of the problem.** Lost feature context, duplicated investigation, and abandoned work that was 80% finished.

---

## 2. Users

Single user, single Linux machine. No multi-user, no sync, no sharing. Optimising for one person's daily driver, not for distribution.

---

## 3. Goals & non-goals

### Goals
- **G1 — Survive the crash.** After a force reboot, produce the exact list of sessions that were alive, and restore any or all of them in one action.
- **G2 — Make drift visible.** One screen showing every work thread across all repos and worktrees, with age and state, so parked features surface instead of disappearing.
- **G3 — Answer "what was I doing here?" without resuming.** Show goal, next step, branch, and PR inline.
- **G4 — Cost nothing at rest.** No latency added to Claude Code turns; no daemon to babysit.

### Non-goals
- **Not a live-session switcher.** Without a multiplexer you cannot attach to an already-running session's TUI — it is bound to another terminal's pty. tmux does *not* solve the crash case either (a force reboot kills the tmux server and everything in it). tmux appears in this design only as an optional bulk-restore target.
- **Not a Claude Code replacement or wrapper.** It launches `claude` and gets out of the way.
- **Not a transcript reader/analytics tool.** Reading full conversations is out of scope.
- **Not multi-machine.** No sync.

---

## 4. Ground truth (verified on this machine, `claude` 2.1.221)

Everything below was confirmed by direct test, not assumed. All of it is **undocumented internal structure** — see Risk R1.

| Source | What it gives us | Durability |
|---|---|---|
| `~/.claude/sessions/<PID>.json` | Live sessions: `pid`, `sessionId`, `cwd`, `name`, `status` (`idle`/`busy`), `startedAt`, `procStart` | **Deleted on process death.** This is the gap. |
| `~/.claude/projects/<slug>/<sessionId>.jsonl` | Transcripts: `ai-title`, `away_summary` (Goal/Next), `pr-link`, `gitBranch`, `cwd` | Permanent |
| `~/.claude/history.jsonl` | `{timestamp, project, sessionId}` per prompt, append-only | **Survives reboot** — the only durable pre-install record |
| `/proc/sys/kernel/random/boot_id` + `/proc/stat` `btime` | Boot identity | Per-boot |

**Scale:** 155 transcript files, of which **59 are subagent transcripts that must be excluded** → ~96 real sessions. 122 MB total, largest single file 5.0 MB. 20 project dirs. **One repo has 24 worktrees.**

**Metadata coverage** across recent transcripts: **90% have `ai-title`**, **80% have `away_summary`**. So for ~4 in 5 sessions the tool can state the goal and next step without opening anything. Example, verbatim:

> *Goal: stop the prod bot citing unreleased "Growth Tools" from its knowledge base. Corpus fix is merged; PR #95 (full-rebuild ingest) is open and verified locally. **Next: merge #95, then say go and I'll rebuild staging.***

**Critical verified constraints:**
1. **`claude --resume <id>` fails from the wrong directory** (`No conversation found with session ID`). Restore *must* `cd` to the exact recorded `cwd`. Confirmed by test.
2. **Worktree sessions resume fine from the parent repo** — resume scope is the git repo plus its linked worktrees.
3. **The project-dir slug is lossy and irreversible.** Both `/` and `.` map to `-`, so `-home-…-experiment--claude-worktrees-scenario-bug` cannot be decoded back to a path. **Always** take `cwd` from a record inside the transcript or from `history.jsonl`.
4. **`procStart` == `/proc/<pid>/stat` field 22** exactly (verified against 3 live sessions). Required to defeat PID reuse.
5. **Hooks merge** across settings entries and run in parallel — adding ours will not disturb the existing `greplica hook ingest` hooks.
6. **There is a zsh function named `claude`** that refuses to start outside a git repo. Restore must `exec` the real binary directly and bypass the shell.

---

## 5. Product shape

A **durable work ledger** with a **restore flow** — three components, one binary:

1. **Hooks** (`SessionStart`, `SessionEnd`, later `Stop`) write session identity into a ledger as it happens. <10 ms, one DB write, no parsing.
2. **Reconciler** — a 60-second systemd user timer that validates liveness, detects crashes via boot-id transition, and does transcript parsing off the interactive path.
3. **TUI** — grouped tree of repo → worktree → session, with state, age, and goal inline. Enter restores.

**Why a ledger and not a live scan:** a live scan shows an empty screen after the exact event we are building for. The ledger's whole purpose is remembering what the registry forgets.

---

## 6. Requirements

### 6.1 Must have (P0)

- **R1 — Crash restore set.** After a force reboot, list exactly the sessions alive at crash time, with title, goal, repo, branch, age, and cwd.
- **R2 — Single restore.** Selecting a thread `cd`s to its exact cwd and `exec`s `claude --resume <id>`, replacing the tool's process.
- **R3 — Backfill.** On install, retroactively populate the ledger for the ~96 pre-existing sessions from `history.jsonl` + transcripts. Backfilled rows must never pollute the crash-restore set.
- **R4 — Grouped listing.** Repo → worktree → session tree. Flat listing is unusable when one repo has 24 worktrees. Repos with no live/crashed sessions collapse by default.
- **R5 — Inline context.** Title, goal/next-step, branch, PR link, age, state, visible without resuming.
- **R6 — Lifecycle states.** `live` (process verified running), `parked` (live but long-idle), `crashed` (died in a reboot — the restore set), `ended` (clean exit or vanished), `archived`/`done` (user-curated).
- **R7 — Zero turn latency.** No `UserPromptSubmit` hook. Hook budget: 10 ms hard.
- **R8 — Rebuildable.** The ledger is *derived state*. `claude-lord rebuild` regenerates it entirely from transcripts + history, preserving only user-authored fields.

### 6.2 Should have (P1)
- **R9** — Bulk restore of the full crash set.
- **R10** — Search across all threads (title, goal, branch, cwd, notes).
- **R11** — Rename and annotate; the auto-derived `backend-agentic-experiment-89` is unreadable.
- **R12** — Mark done / archive, so finished work leaves the list.
- **R13** — Kill a live session.
- **R14** — `claude-lord doctor`: assert every format assumption still holds and name which broke.

### 6.3 Could have (P2)
- **R15** — Flag threads untouched >7 days for explicit archive/resume decision.
- **R16** — PR status enrichment via `gh` for rows with a `pr_url`.
- **R17** — Recreate a deleted worktree (`git worktree add`) before restoring.

---

## 7. Technical approach

Produced and verified by a senior-engineer agent; measurements are from this machine.

### 7.1 Stack: **Go + Bubble Tea / Bubbles / Lipgloss — one static binary**

| Candidate | Cold start | Tree/list UI | Hackability | Packaging | Verdict |
|---|---|---|---|---|---|
| **Go + Bubble Tea** | **<10 ms** | **Excellent** (`bubbles.list`, `lipgloss/tree`) | Good | **1 static binary** | **Chosen** |
| Bun + Ink | <10 ms | Fair (hand-rolled lists) | Excellent (your TS) | 1 binary | Runner-up |
| Rust + Ratatui | <10 ms | Fair (immediate-mode) | Poor | 1 binary | No |
| Python + Textual | **310 ms warm / 1.07 s cold** | Excellent | Good | venv + split | **Disqualified** |
| Bash + fzf | <10 ms | Poor | Excellent | Trivial | Phase 0 only |

**Reasoning.** The hook needs <100 ms; the TUI needs rich widgets. Those are only *different jobs* in an interpreted language — with a compiled binary, `claude-lord hook` does one SQLite upsert in <10 ms and `claude-lord` launches the TUI, from the same artifact. **Needing a language split is itself an argument against the language that needs it.**

Textual was the strongest challenger on widget quality, but a 310 ms–1.07 s import cost on a constantly-invoked tool is the exact friction that makes you stop using your own tool — and it forces a venv on the hot path of every turn across 7 sessions.

Rust matches Go's runtime but loses on hackability: Ratatui is immediate-mode, so adding a column is an afternoon rather than ten minutes.

Bun + Ink is genuinely defensible — <10 ms start, `bun:sqlite`, compiles to one binary, and it's TypeScript you already write daily. **If weekly hacking matters more than widget quality, pick this instead.** It loses because Ink lacks first-class list/table/viewport widgets, while `bubbles` ships a filterable `list` and `lipgloss` ships a **`tree` renderer** — which *is* the worktrees-nested-under-repo view, for free.

SQLite driver: **`modernc.org/sqlite`** (pure Go, no cgo — verified building here).

### 7.2 Storage: SQLite in WAL mode

`~/.local/state/claude-lord/ledger.db`.

JSONL was rejected because the ledger is **mutable** (rename, annotate, archive) — every mutation is a full rewrite racing seven appending hooks. A directory of JSON files avoids write contention but makes "everything alive at boot N, grouped by repo, sorted by recency" a directory scan on every keystroke, with no transaction.

WAL gives serialised multi-writer with non-blocking readers — precisely the 5–7-concurrent-hooks case — plus atomic writes and `ALTER TABLE ADD COLUMN` evolution.

```
PRAGMA journal_mode=WAL;  PRAGMA busy_timeout=3000;
PRAGMA synchronous=NORMAL;  PRAGMA foreign_keys=ON;
```

`synchronous=NORMAL` can lose the last few commits on power loss but **cannot corrupt** — correct when the alternative is an fsync on every turn.

**Core tables:** `boots` (boot_id, booted_at, first_seen, last_seen, ended_cleanly) · `sessions` (identity, cwd, repo_root, worktree_root, git_branch, title, user_title, goal, pr_url, state, status, pid, proc_start, last_boot_alive, first_seen, last_seen, end_reason, origin, notes) · `events` (append-only audit) · `transcript_cache` (parse watermarks) · `sessions_fts` (FTS5 search).

The crash query is one indexed statement:
```sql
SELECT * FROM sessions
WHERE last_boot_alive = :previous_boot_id
  AND state IN ('live','crashed')
ORDER BY last_seen DESC;
```

### 7.3 Crash detection: boot-id is the spine

Three independent signals; none sufficient alone.

- **A — Boot identity.** `/proc/sys/kernel/random/boot_id` regenerates each boot. **This is what closes the central gap**: the registry forgets, but ledger rows still carry the *previous* `boot_id`, and by definition those never received a `SessionEnd`.
- **B — pid + procStart.** A session is live iff `/proc/<pid>` exists **and** `stat` field 22 matches `procStart`. Without the second check, PID reuse silently resurrects dead sessions.
- **C — Heartbeat.** `last_seen`, bumped by every hook fire and scan.

| What happened | Signal | State |
|---|---|---|
| `/exit` or Ctrl-D | `SessionEnd` fires with `reason` | `ended` |
| Killed while machine stayed up | No `SessionEnd`; registry gone / pid mismatch; **boot_id unchanged** | `ended` (`vanished`) |
| **Force reboot** | No `SessionEnd`; `last_boot_alive` ≠ current boot; prior boot not marked clean | **`crashed`** ← restore set |
| Clean reboot | As above, but prior boot marked clean | `ended` (`shutdown`) |

Distinguishing clean reboot needs a tiny systemd user oneshot (`Before=shutdown.target`) writing `ended_cleanly`. **Ship it as Phase 3 polish** — without it a clean reboot also shows as `crashed`, which is the *safe* failure direction: over-offering restore beats losing sessions.

**The reconciler must exist even with perfect hooks** — hooks only fire for sessions started after install, `SessionEnd` is explicitly documented as unreliable for critical cleanup (and cannot fire on SIGKILL), and the 60 s scan is the only thing catching a session that dies between turns.

### 7.4 Transcript parsing: 64 KB reverse tail + watermarks

122 MB across ~96 files makes full parsing on launch impossible.

**Measured:** the last `ai-title`/`away_summary` sits **within ~700 bytes of EOF in 7 of 8** large files sampled (worst case 26 KB). A **64 KB tail read captures it in essentially every real case.**

1. `stat` → `(size, mtime_ns, inode)`; if unchanged vs `transcript_cache`, **return cached without opening the file** (the common path).
2. Changed → `pread` the last 64 KiB, discard the partial first line, **iterate lines in reverse**, stop at the first hit per field.
3. Still missing → widen once to 1 MiB, then mark `full_scan_done` and never rescan unless the file grows. (10% genuinely lack a title, 20% lack a summary.)

Transcripts are strictly append-only, so `size` is a monotonic version number; `inode` guards wholesale replacement.

**Parse defensively** — unmarshal to `map[string]any` not structs, skip unknown `type` values silently, tolerate a malformed final line (tailing a file being actively appended *will* catch partial writes).

**Who parses:** the `Stop` hook sets a `needs_rescan` flag and exits — **never parses on the hot path**. The reconciler parses flagged files. The TUI renders from cache on first paint and updates rows asynchronously via `tea.Cmd`; it must never block on I/O before first paint.

### 7.5 Restore: `syscall.Exec` after `chdir`

```go
tea.Program.Quit()          // restore terminal first
syscall.Chdir(row.Cwd)      // MUST be the exact recorded cwd
syscall.Exec(claudePath, []string{"claude", "--resume", row.SessionID}, os.Environ())
```

`exec(2)` replaces the process image — no orphan parent holding a pty, no double signal handling, no Ctrl-C ambiguity. A subprocess leaves `claude-lord` in the tree forever doing `wait()` with subtly wrong SIGWINCH/SIGINT routing.

Resolve and exec the **real binary**, not the shell — the zsh `claude` function refuses to run outside a git repo. `syscall.Exec` bypasses the shell automatically; do not route through `zsh -c`.

Print-a-command-for-eval was rejected: it needs a shell wrapper function, breaks outside zsh, and makes error reporting awful.

**Bulk restore — the honest constraint.** N interactive sessions need N ttys; `exec` gives one. Implemented as a **pluggable backend**, with the ledger/TUI/hooks having **zero tmux dependency**:

- `exec` (default, always available) — single restore.
- `print` (always available) — emits a paste-able script of `cd && claude --resume` lines.
- `tmux` (if on PATH) — one session, one window per thread named `repo/branch`, then `exec tmux attach`.

Prompt **once** on first bulk restore offering to install tmux, or print instead. Note `claude` already ships a `--tmux` flag, suggesting tmux is the first-party-blessed multi-session substrate. A machine without tmux loses only bulk restore.

### 7.6 Repo / worktree grouping

Resolve via git, **not** by pattern-matching `.claude/worktrees/` (that's a convention of your tooling, not a guarantee):

```
common := git -C cwd rev-parse --path-format=absolute --git-common-dir
top    := git -C cwd rev-parse --show-toplevel
repo_root     := trimSuffix(common, "/.git")   # the MAIN worktree root
worktree_root := top
is_worktree   := repo_root != worktree_root
```

`--path-format=absolute` is essential — without it git returns a *relative* `.git` from the main worktree.

**Caching is mandatory:** 3 subprocess spawns × 96 sessions = 288 forks per launch. Resolve **once at write time** and persist; the TUI reads columns and never shells out. Refresh branch only for `live` rows in the 60 s scan.

Deleted worktree dirs render as `cwd missing` with an offer to `git worktree add` it back (R17) or open the transcript in `$PAGER`.

---

## 8. Risks

| # | Risk | Sev | Mitigation |
|---|---|---|---|
| **R1** | **Claude Code changes on-disk formats.** Every input is undocumented internal structure. This is the tool's foundational bet. | **High** | Isolate all format knowledge in one `internal/claudefs` package. Parse permissively (maps, skip unknown, tolerate missing). Ship `claude-lord doctor` asserting each expectation and naming which broke. Record the `version` field per session to bisect breaks to a release. Cross-check against the documented `claude agents --json` where it suffices — but keep reading the raw registry, since only it exposes `procStart`. |
| **R2** | **Hook latency regression** — hooks block the turn, and `greplica` already runs on `UserPromptSubmit` and `Stop`. | High | **Register no `UserPromptSubmit` hook at all**; `Stop` gives equivalent granularity off the keystroke path, and `history.jsonl` already records every prompt. One upsert, no parsing, no git, no network. On lock contention, spool to a fallback file and **exit 0** — never exit non-zero (exit 2 surfaces stderr to the user). |
| **R3** | Stale/corrupt ledger | Med | The ledger is **derived state**. `rebuild` regenerates from transcripts + history, preserving `user_title`/`notes`/`archived_at` in a separate table. `VACUUM INTO` backup before migrations; auto-quarantine on `SQLITE_CORRUPT`. |
| **R4** | Boot chain broken if the reconciler never ran under a boot | Med | systemd timer with `Persistent=true`, `WantedBy=default.target`; plus `ensureBoot()` at the top of every hook and TUI launch. |
| **R5** | `SessionEnd` unreliable (undocumented for signals, absent on SIGKILL) | Med | Never treated as required — boot-id + reconciler is primary; `SessionEnd` only upgrades `vanished` to a precise reason. |
| **R6** | Restore fails: cwd deleted | Med | Detect at render; offer worktree recreation or transcript-in-pager. |
| **R7** | The tool becomes another thing to manage | Low | **No daemon.** A 60 s systemd user timer running a short-lived process. Nothing to leak or restart. |

---

## 9. Build plan

### Phase 0 — validation (one afternoon, throwaway)
A ~40-line zsh function: `jq` over `history.jsonl` → dedupe by sessionId → `fzf` → `cd && claude --resume`. Solves ~40% of the drift pain immediately and **validates that I actually reach for a restore tool** before any Go is written. Deleted once Phase 1 lands.

### Phase 1 — solve the force-reboot (~2 days) ← *the whole point*
1. Go module, `modernc.org/sqlite`, schema v1, WAL pragmas.
2. `claude-lord hook` — stdin JSON → `ensureBoot()` → one upsert → exit. **<10 ms.**
3. Register `SessionStart` + `SessionEnd` as **additional** entries in `~/.claude/settings.json` (hooks merge; `greplica` untouched). **Requires explicit approval — see §11.**
4. `claude-lord scan` — registry parse, pid+procStart validation, boot-transition crash marking. systemd user timer, 60 s.
5. `claude-lord backfill` — `history.jsonl` + transcript tail-parse for the ~96 existing sessions.
6. `claude-lord restore --last-crash` — **no TUI yet**: numbered crash set with title/goal; `--print` emits a script; an index arg `exec`s one.

**Exit criterion:** force-reboot with 5 sessions open; `restore --last-crash` lists exactly those 5 with correct cwds. *Nothing else matters until this is true.*

### Phase 2 — the TUI (~3 days)
7. Bubble Tea + `bubbles.list` + `lipgloss/tree`: repo → worktree → session, with badges, relative age, inline goal. Cache-first paint.
8. Enter → `Quit()` → `Chdir` → `syscall.Exec`.
9. Transcript worker pool + watermarks; add the flag-only `Stop` hook.
10. `/` search over FTS5.
11. `claude-lord doctor`.

### Phase 3 — curation (~2 days)
12. Rename, notes, mark done, archive; kill live session (SIGTERM on validated pid+procStart).
13. Bulk restore: `print` backend + tmux backend behind a one-time prompt.
14. Clean-shutdown systemd unit, so deliberate reboots stop showing as `crashed`.

### Phase 4 — only if pain persists
15. `PreCompact`/`PostCompact` hooks to snapshot goal state before context is lost.
16. PR enrichment via `gh`.
17. Weekly digest of threads untouched >7 days.

---

## 10. Success metrics

- **Primary:** after the next force reboot, every session that was open is restored — measured as *zero* threads recovered by memory or manual directory hunting.
- **Secondary:** no session sits in `parked` >7 days without an explicit archive/resume decision.
- **Guardrail:** no measurable added latency to Claude Code turns (hook p99 <10 ms).
- **Adoption:** the tool is opened daily. If Phase 0 isn't reached for in week one, stop and rethink the premise.

---

## 11. Open decisions

1. **Stack confirmation** — Go (recommended) vs Bun+Ink (defensible if weekly hacking outranks widget quality). *Needs your call before Phase 1.*
2. **Modifying `~/.claude/settings.json`** — Phase 1 step 3 adds hook entries to your live Claude Code config alongside the existing `greplica` hooks. **This will not be done without explicit approval.**
3. **tmux** — install it purely as a bulk-restore target? Not required for anything else, and can be deferred to Phase 3.
4. **Retention** — should `ended`/`archived` threads age out of the ledger, or is it permanent history?
