package gh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestParseView(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     Status
		wantErr  bool
	}{
		{"open approved draft", `{"isDraft":true,"reviewDecision":"APPROVED","state":"OPEN"}`,
			Status{"OPEN", "APPROVED", true}, false},
		{"merged no review", `{"isDraft":false,"reviewDecision":"","state":"MERGED"}` + "\n",
			Status{"MERGED", "", false}, false},
		{"null review", `{"state":"CLOSED","reviewDecision":null}`, Status{"CLOSED", "", false}, false},
		{"lowercase normalised", `{"state":"open","reviewDecision":"changes_requested"}`,
			Status{"OPEN", "CHANGES_REQUESTED", false}, false},
		{"unknown fields ignored", `{"state":"OPEN","extra":1}`, Status{"OPEN", "", false}, false},
		{"missing state", `{"reviewDecision":"APPROVED"}`, Status{}, true},
		{"odd state", `{"state":"QUEUED"}`, Status{}, true},
		{"not json", `To get started with GitHub CLI`, Status{}, true},
		{"empty", ``, Status{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseView([]byte(tc.in))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		name        string
		code        int
		stderr      string
		unavailable bool
	}{
		{"auth exit code", 4, "", true},
		{"not logged in", 1, "To get started with GitHub CLI, please run:  gh auth login\n", true},
		{"keyring under systemd", 1, "failed to read token from keyring: dbus: couldn't determine address", true},
		{"secret service", 1, "The name org.freedesktop.secrets was not provided by any .service files (Secret Service)", true},
		{"bad token", 1, "HTTP 401: Bad credentials (https://api.github.com/graphql)", true},
		{"missing PR is per-URL", 1, "GraphQL: Could not resolve to a PullRequest with the number of 9.", false},
		{"no access is per-URL", 1, "GraphQL: Could not resolve to a Repository with the name 'o/r'.", false},
		{"silent failure", 1, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Classify(tc.code, tc.stderr)
			if err == nil {
				t.Fatal("nil error")
			}
			if got := errors.Is(err, ErrUnavailable); got != tc.unavailable {
				t.Errorf("unavailable = %v, want %v (%v)", got, tc.unavailable, err)
			}
		})
	}
}

func TestFromEnv(t *testing.T) {
	for _, tc := range []struct {
		gh, bin string
		wantOn  bool
		wantBin string
	}{
		{"", "", true, "gh"},
		{"1", "/opt/gh", true, "/opt/gh"},
		{"0", "", false, ""},
		{"off", "", false, ""},
	} {
		t.Setenv("CLAUDE_LORD_GH", tc.gh)
		t.Setenv("CLAUDE_LORD_GH_BIN", tc.bin)
		c, on := FromEnv()
		if on != tc.wantOn || c.Bin != tc.wantBin {
			t.Errorf("GH=%q BIN=%q: (%q,%v), want (%q,%v)", tc.gh, tc.bin, c.Bin, on, tc.wantBin, tc.wantOn)
		}
	}
}

// View end to end against a fake gh: success parses, a missing binary and an
// auth failure are both ErrUnavailable.
func TestViewWithFakeBinary(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ok := write("gh-ok", `echo '{"state":"OPEN","reviewDecision":"REVIEW_REQUIRED","isDraft":false}'`)
	unauth := write("gh-unauth", "echo 'please run:  gh auth login' >&2; exit 4")
	ctx := context.Background()

	st, err := Client{Bin: ok}.View(ctx, "https://github.com/o/r/pull/1")
	if err != nil || st != (Status{"OPEN", "REVIEW_REQUIRED", false}) {
		t.Errorf("ok: %+v %v", st, err)
	}
	if _, err := (Client{Bin: unauth}).View(ctx, "u"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("unauth: %v", err)
	}
	if _, err := (Client{Bin: filepath.Join(dir, "nope")}).View(ctx, "u"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("missing: %v", err)
	}
}
