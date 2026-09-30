// Package gh asks the GitHub CLI what state a pull request is in.
//
// Shelling out to `gh` rather than calling the API directly is the point: gh
// already owns the user's credentials (keyring, GH_TOKEN, enterprise hosts),
// so this tool never has to store or even see a token.
//
// Everything here is best-effort. A PR badge is decoration on a session list;
// no failure in this package may cost the caller more than a missing badge.
package gh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Status is GitHub's view of one PR.
type Status struct {
	State  string // OPEN | MERGED | CLOSED
	Review string // APPROVED | CHANGES_REQUESTED | REVIEW_REQUIRED | ""
	Draft  bool
}

// Fields is the --json selector matching Status.
const Fields = "state,reviewDecision,isDraft"

// ErrUnavailable means no PR can be answered right now — gh missing, not
// logged in, or its credential store unreachable. Callers should stop the
// batch rather than try every remaining URL into the same wall.
var ErrUnavailable = errors.New("gh unavailable")

// Client runs gh.
type Client struct {
	Bin string
}

// FromEnv returns the configured client and whether PR enrichment is enabled.
//
// CLAUDE_LORD_GH=0 disables it (for machines with no GitHub at all, or where
// the API calls are unwelcome); CLAUDE_LORD_GH_BIN points at a gh that is not
// on PATH — the systemd user manager's PATH is much shorter than a login
// shell's.
func FromEnv() (Client, bool) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CLAUDE_LORD_GH"))) {
	case "0", "false", "no", "off":
		return Client{}, false
	}
	bin := os.Getenv("CLAUDE_LORD_GH_BIN")
	if bin == "" {
		bin = "gh"
	}
	return Client{Bin: bin}, true
}

// View fetches the status of the PR at url. The caller's ctx carries the
// timeout; gh hangs on a stalled network rather than failing.
func (c Client) View(ctx context.Context, url string) (Status, error) {
	cmd := exec.CommandContext(ctx, c.Bin, "pr", "view", url, "--json", Fields)
	// gh would otherwise try to prompt (it never can: no tty) or page output.
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_PAGER=cat", "NO_COLOR=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return Status{}, fmt.Errorf("gh pr view %s: %w", url, ctx.Err())
		}
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return Status{}, fmt.Errorf("%w: %s not found", ErrUnavailable, c.Bin)
		}
		return Status{}, Classify(code, stderr.String())
	}
	return ParseView(out)
}

// AuthStatus reports whether gh is installed and logged in, for doctor.
func (c Client) AuthStatus(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, c.Bin, "auth", "status")
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return Classify(ee.ExitCode(), buf.String())
		}
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return nil
}

// ParseView decodes `gh pr view --json state,reviewDecision,isDraft`.
//
// State is required — without it there is nothing to record, and writing an
// empty state would make a merged PR look unknown again. The other two are
// optional because gh omits or nulls them on some hosts and PR kinds.
func ParseView(out []byte) (Status, error) {
	var m struct {
		State          string `json:"state"`
		ReviewDecision string `json:"reviewDecision"`
		IsDraft        bool   `json:"isDraft"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &m); err != nil {
		return Status{}, fmt.Errorf("parse gh output: %w", err)
	}
	st := strings.ToUpper(strings.TrimSpace(m.State))
	switch st {
	case "OPEN", "MERGED", "CLOSED":
	default:
		return Status{}, fmt.Errorf("parse gh output: unexpected state %q", m.State)
	}
	return Status{
		State:  st,
		Review: strings.ToUpper(strings.TrimSpace(m.ReviewDecision)),
		Draft:  m.IsDraft,
	}, nil
}

// Classify turns a failed gh run into either ErrUnavailable (nothing will
// work this run) or a per-PR error (this URL is bad; others may be fine).
//
// gh exits 4 when authentication is required. The keyring cases matter under
// a systemd user service: gh stores its token in the desktop secret service by
// default, and a service started before login — or on a headless box — has no
// session bus to reach it, which gh reports as a keyring error, not exit 4.
func Classify(exitCode int, stderr string) error {
	msg := strings.TrimSpace(stderr)
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	low := strings.ToLower(stderr)
	switch {
	case exitCode == 4,
		strings.Contains(low, "gh auth login"),
		strings.Contains(low, "not logged in"),
		strings.Contains(low, "keyring"),
		strings.Contains(low, "secret service"),
		strings.Contains(low, "dbus"),
		strings.Contains(low, "bad credentials"),
		strings.Contains(low, "http 401"):
		return fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	if msg == "" {
		msg = fmt.Sprintf("exit %d", exitCode)
	}
	return errors.New(msg)
}
