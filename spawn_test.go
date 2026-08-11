package main

import (
	"strings"
	"testing"
)

// Every emulator spells "run this here" differently, and a spec that drops the
// directory or mangles the command fails only at the moment someone tries to
// restore. Assert the invariant instead: both survive, whatever the spelling.
func TestSpecsCarryDirAndCommand(t *testing.T) {
	dir := "/home/u/my repo"
	argv := []string{"/usr/bin/claude", "--resume", "abc-123"}

	for _, spec := range termSpecs {
		joined := strings.Join(spec.args(dir, argv), " ")
		if !strings.Contains(joined, dir) {
			t.Errorf("%s: cwd missing from %q", spec.bin, joined)
		}
		for _, a := range argv {
			if !strings.Contains(joined, a) {
				t.Errorf("%s: %q missing from %q", spec.bin, a, joined)
			}
		}
	}
}

// The cd wrapper is the one path that builds a shell command line, so it is the
// one path where an unquoted path could be split or interpreted.
func TestCdWrappedQuotes(t *testing.T) {
	got := cdWrapped("/home/u/my repo", []string{"claude", "--resume", "x"})
	script := got[len(got)-1]
	if !strings.Contains(script, `cd '/home/u/my repo' && exec 'claude' '--resume' 'x'`) {
		t.Fatalf("bad wrapper script: %q", script)
	}
}

// An override naming an emulator we know should be driven by its real flags,
// not by the generic fallback.
func TestTerminalOverride(t *testing.T) {
	t.Setenv("CLAUDE_LORD_TERMINAL", "/opt/kitty/bin/kitty")
	spec, ok := terminalSpec()
	if !ok || spec.bin != "/opt/kitty/bin/kitty" {
		t.Fatalf("got %q, %v", spec.bin, ok)
	}
	if got := strings.Join(spec.args("/w", []string{"c"}), " "); got != "--directory /w c" {
		t.Fatalf("expected kitty flags, got %q", got)
	}

	t.Setenv("CLAUDE_LORD_TERMINAL", "some-unknown-term")
	spec, _ = terminalSpec()
	if got := strings.Join(spec.args("/w", []string{"c"}), " "); !strings.HasPrefix(got, "-e sh -c ") {
		t.Fatalf("expected generic fallback, got %q", got)
	}
}

// Enter must not end the picker: the whole point of spawning a window is that
// the list is still there for the next session. Even a failed spawn — this cwd
// does not exist — leaves the model running, with the reason on screen.
func TestEnterKeepsPickerAlive(t *testing.T) {
	m := newModel(fixture(), "")
	m = press(m, "enter")
	if m.chosen != nil {
		t.Fatal("enter should spawn a window, not hand over this terminal")
	}
	if m.status == "" || !m.statusErr {
		t.Fatalf("expected a failure reported in the status line, got %q", m.status)
	}
}

// `r` is the escape hatch for terminals we cannot spawn into, and keeps the
// original exec-in-place behaviour.
func TestResumeHereChooses(t *testing.T) {
	m := newModel(fixture(), "")
	m = press(m, "r")
	if m.chosen == nil {
		t.Fatal("r should select a session for in-place resume")
	}
}
