package main

import (
	"fmt"
	"os"

	"github.com/Amitrochates/claude-lord/internal/claudefs"
	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// cmdDoctor asserts every assumption this tool makes about Claude Code's
// on-disk layout, and names exactly which one broke.
//
// This exists because all of it is undocumented internal structure that can
// change in any release. When something breaks, the failure should be one
// legible line here rather than a silently empty session list.
func cmdDoctor() int {
	fails := 0
	check := func(name string, ok bool, detail string) {
		mark := "ok  "
		if !ok {
			mark = "FAIL"
			fails++
		}
		fmt.Printf("  [%s] %-38s %s\n", mark, name, detail)
	}

	fmt.Println("claude-lord doctor")
	fmt.Println()
	fmt.Println("claude code layout:")

	if st, err := os.Stat(claudefs.Root()); err == nil && st.IsDir() {
		check("~/.claude exists", true, claudefs.Root())
	} else {
		check("~/.claude exists", false, "not found")
	}

	// Live registry: must parse, and must expose procStart — the field the
	// PID-reuse defence depends on. `claude agents --json` covers most of this
	// registry's content, but not procStart, which is why we read it raw.
	live, err := claudefs.LiveSessions()
	check("live registry parses", err == nil, fmt.Sprintf("%d live session(s)", len(live)))
	if len(live) > 0 {
		hasProcStart := false
		for _, l := range live {
			if l.ProcStart != "" {
				hasProcStart = true
				break
			}
		}
		check("registry exposes procStart", hasProcStart,
			"needed to defeat PID reuse")
	} else {
		fmt.Println("  [warn] no live sessions — cannot verify procStart right now")
	}

	// history.jsonl: the durable backstop.
	hist, err := claudefs.ReadHistory()
	check("history.jsonl readable", err == nil && len(hist) > 0,
		fmt.Sprintf("%d distinct session(s)", len(hist)))

	// Transcripts: subagent logs must be excluded, and titles must be findable
	// in the tail window.
	paths, err := claudefs.ListTranscripts()
	check("transcripts enumerable", err == nil && len(paths) > 0,
		fmt.Sprintf("%d transcript(s), subagents excluded", len(paths)))

	titled, goaled, scanned := 0, 0, 0
	for _, p := range paths {
		if scanned >= 40 {
			break
		}
		info, err := claudefs.ParseTail(p)
		if err != nil {
			continue
		}
		scanned++
		if info.Title != "" {
			titled++
		}
		if info.Goal != "" {
			goaled++
		}
	}
	check("ai-title found in tail window", titled > 0,
		fmt.Sprintf("%d/%d sampled", titled, scanned))
	check("away_summary found in tail window", goaled > 0,
		fmt.Sprintf("%d/%d sampled", goaled, scanned))

	// Boot identity: the crash-detection spine.
	boot, err := ledger.ReadBoot()
	check("boot_id readable", err == nil && boot.ID != "", boot.ID)
	check("btime readable", boot.BootedAt > 0,
		fmt.Sprintf("booted at unix %d", boot.BootedAt))

	// The claude binary we exec on restore.
	bin := claudefs.ClaudeBinary()
	_, statErr := os.Stat(bin)
	check("claude binary resolvable", statErr == nil || bin == "claude", bin)

	fmt.Println("\nledger:")
	db, err := ledger.Open(ledger.DefaultPath())
	if err != nil {
		check("ledger opens", false, err.Error())
		fmt.Printf("\n%d check(s) failed\n", fails)
		return 1
	}
	defer db.Close()
	check("ledger opens", true, db.Path)
	check("fts5 available", db.HasFTS, "search falls back to LIKE if absent")

	var n int
	_ = db.SQL().QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n)
	check("sessions tracked", true, fmt.Sprintf("%d row(s)", n))

	var boots int
	_ = db.SQL().QueryRow(`SELECT COUNT(*) FROM boots`).Scan(&boots)
	check("boots recorded", true,
		fmt.Sprintf("%d — crash detection needs >=2 to ever fire", boots))

	doctorIntegrations(db, check)

	if fails == 0 {
		fmt.Println("\nall checks passed")
		return 0
	}
	fmt.Printf("\n%d check(s) failed\n", fails)
	return 1
}
