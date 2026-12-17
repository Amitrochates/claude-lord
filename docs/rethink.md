# claude-lord: rethink, feature table, polish plan

## 1. What claude-lord is today

A Linux-only ledger of Claude Code sessions plus one human front end.

| Layer | What it is | Strength |
|---|---|---|
| **Ledger** (SQLite) | sessions, boots, events, prompts (+FTS), PR cache, feature/task, user curation | derived state, rebuildable; crash detection via `boot_id` is genuinely novel |
| **Reconciler** (60s systemd timer) + optional hooks | keeps the ledger true without the user doing anything | survives SIGKILL / reboots, where hooks alone cannot |
| **Picker TUI** | grouped tree, query language, curation, spawn-in-window | the only surface with the full feature set |
| **CLI** | `list/search/show/restore/busy/...` | grew as a thin mirror of the TUI; partial `--json` |
| **Integration contract** | `CLAUDE_LORD_WORKSPACES`, `busy`, task cmd templates | tool-agnostic, no linking |

**The framing problem.** The ledger is the product; the TUI is one client. The README and
the CLI are written as if the TUI is the product and the CLI an afterthought. An agent
(Claude in this repo, 2026-12-14) restored 9 sessions faster than the picker would, but
had to:

- map "open on Friday" → "lost to last reboot" itself (no time query),
- parse `--print` text with awk (no `--json` on `restore`),
- write its own terminal-spawning loop (`spawnResume` exists, CLI can't reach it),
- bypass the user's `claude()` shell wrapper (claude-lord execs the bare binary).

## 2. Repositioning

> **The session ledger for Claude Code.** What's open, what crashed, what each
> session was about, and how to bring it back. Ask it yourself, or ask your agent.

Three equal clients over one ledger:

1. **Humans**: picker TUI (unchanged role).
2. **Agents**: CLI with a stable JSON contract, plus a shipped Claude Code skill.
3. **Other tools**: `busy`, workspace contract, hooks (unchanged role).

Design rule: *every capability lands in the CLI first, with `--json`; the TUI calls the
same code.* No TUI-only verbs.

## 3. Need → feature table

Priority: **P0** blocks the agent use case, **P1** makes it good, **P2** is publishing polish.
Status: **have / partial / missing**.

| # | Need (who) | Feature | Status | Pri |
|---|---|---|---|---|
| N1 | Know what crashed (both) | crash detection via `boot_id` + clean-shutdown unit | have | — |
| N2 | Find a session by what I said (both) | `search`, prompt FTS, query language | have | — |
| N3 | Curate (human) | rename / note / done / archive, mark-and-act | have | — |
| N4 | Safe worktree deletion (tools) | `busy <path>` exit-code contract | have | — |
| N5 | Restore by time window ("what was open Friday") (both) | `list --open-at <date>` / `--alive-between a..b`, and query tokens `open:2026-12-11`, `seen:<3d` | missing | P0 |
| N6 | Bulk restore without a human picking (agent) | `restore <query or ids...> --spawn` opens each in a window via `spawnIn`; `--dry-run` | partial (TUI only) | P0 |
| N7 | Machine-readable everything (agent) | `--json` on `restore`, `scan`, `doctor`, `busy` (has), curation verbs; one documented schema with `schema_version` | partial | P0 |
| N8 | Respect the user's launcher (both) | `CLAUDE_LORD_LAUNCH` template, e.g. `zsh -ic 'claude --anywhere --resume {id}'`; used by restore, spawn, `--print`, `resume_cmd` | missing | P0 |
| N9 | Never block on a TTY (agent) | non-interactive by default when stdin isn't a TTY; `--yes` for confirms; stable exit codes (0 ok, 1 nothing/refused, 2 usage, 3 ambiguous id) | partial | P0 |
| N10 | Agents discover it (agent) | ship a Claude Code skill (`claude-lord install-skill`): when to use, query cheatsheet, JSON fields | missing | P1 |
| N11 | Resume with context (agent) | `show <id> --brief`: title, goal, last msg, branch, PR, task, in ≤10 lines, the handoff an agent reads before resuming | partial (`show` is verbose) | P1 |
| N12 | Restore result report (both) | after spawn: per-session `{id, window, ok, error}` | missing | P1 |
| N13 | Restore into tabs vs windows (human) | `--tabs` where the emulator supports it (ptyxis, kitty, wezterm, gnome-terminal) | missing | P1 |
| N14 | Group restore by feature (both) | `restore feature:<f> --spawn` (falls out of N6 + query) | missing | P1 |
| N15 | Answer "what was I doing on X day" (both) | `timeline [--day d]`: sessions active per day with goals | missing | P1 |
| N16 | Tell me about drift (human) | `stale`: live/parked > N days, PR merged but session not done | partial (query can do it) | P2 |
| N17 | Optional MCP server (agent) | `claude-lord mcp`: list/search/show/restore as tools | missing | P2, only if the skill proves insufficient |
| N18 | Install in one line (human) | release binaries (goreleaser), `install.sh` from curl, AUR/Homebrew-linux | partial | P2 |
| N19 | Honest scope (human) | README leads with the problem + agent example; "Linux only", "reads Claude Code internals", "all local" up top | partial | P2 |
| N20 | Survive Claude Code changes (both) | `doctor` versioned against tested Claude Code versions; CI job against latest | partial | P2 |
| N21 | Name (publishing) | trademark check; consider a neutral name (e.g. `sessionledger`, `cc-ledger`) with `claude-lord` kept as alias locally | open | P2 |

## 4. What to cut or demote

- `restore <n>` row numbers: fragile for agents (list order shifts). Keep for humans,
  document ids as the contract.
- `ui [filter]` duplicates `ui` + `tab`; fold into `claude-lord ui <query>`.
- `backfill` as a user verb: run implicitly on first open of an empty ledger.

## 5. Polish order

1. **Agent contract (P0):** N7 JSON schema doc, N9 exit codes/non-TTY, N5 time queries,
   N8 launch template, N6 `restore --spawn`. One branch, CLI-only, TUI rewired onto it.
2. **Agent ergonomics (P1):** N10 skill, N11 brief, N12 report, N13 tabs, N15 timeline.
3. **Publishing (P2):** README rewrite (positioning above, an agent transcript as the
   first example), N21 naming, N18 releases, N20 CI.

## 6. Open questions for the owner

- Rename before publishing, or publish as-is and rename if asked?
- Skill only, or skill + MCP from day one?
- Keep Linux-only (boot_id) or add a degraded macOS mode (no crash detection,
  everything else works)? That doubles the audience.
