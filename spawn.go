package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Amitrochates/claude-lord/internal/claudefs"
	"github.com/Amitrochates/claude-lord/internal/ledger"
)

// Restoring a session hands the terminal to an interactive `claude --resume`,
// which means one session per tty. Exec'ing in place therefore costs the picker
// itself — you get one restore per launch, and the list you were working
// through is gone. So the picker spawns each session into its own window and
// stays put: pick, launch, pick again.
//
// "Its own window" means a tmux window when inside tmux, and a new OS window
// from the running terminal emulator otherwise.

// termSpec turns "run argv in dir" into the argv of one specific terminal
// emulator. Every emulator spells this differently, and the differences are not
// guessable — hence a table rather than a heuristic.
type termSpec struct {
	bin  string
	args func(dir string, argv []string) []string
}

// Ordered by preference: emulators whose working-directory flag is unambiguous
// come first. A leading match from the running terminal (detectTerminal) wins
// over this order anyway; this is the fallback sweep of $PATH.
var termSpecs = []termSpec{
	{"kitty", func(dir string, argv []string) []string {
		return append([]string{"--directory", dir}, argv...)
	}},
	{"ghostty", func(dir string, argv []string) []string {
		return append([]string{"--working-directory=" + dir, "-e"}, argv...)
	}},
	{"wezterm", func(dir string, argv []string) []string {
		return append([]string{"start", "--cwd", dir, "--"}, argv...)
	}},
	{"alacritty", func(dir string, argv []string) []string {
		return append([]string{"--working-directory", dir, "-e"}, argv...)
	}},
	{"foot", func(dir string, argv []string) []string {
		return append([]string{"--working-directory=" + dir}, argv...)
	}},
	{"gnome-terminal", func(dir string, argv []string) []string {
		return append([]string{"--working-directory=" + dir, "--"}, argv...)
	}},
	// Ptyxis is the GNOME/Ubuntu default from 25.10 on, and notably does *not*
	// accept the `-e` that the x-terminal-emulator alternative implies — it must
	// be matched by name to be driven correctly.
	{"ptyxis", func(dir string, argv []string) []string {
		return append([]string{"--new-window", "-d", dir, "--"}, argv...)
	}},
	{"kgx", func(dir string, argv []string) []string {
		return append([]string{"--working-directory=" + dir, "--"}, argv...)
	}},
	{"konsole", func(dir string, argv []string) []string {
		return append([]string{"--workdir", dir, "-e"}, argv...)
	}},
	{"tilix", func(dir string, argv []string) []string {
		return []string{"--working-directory=" + dir, "-e", shellJoin(argv)}
	}},
	{"xfce4-terminal", func(dir string, argv []string) []string {
		return []string{"--working-directory=" + dir, "--command=" + shellJoin(argv)}
	}},
	{"terminator", func(dir string, argv []string) []string {
		return []string{"--working-directory=" + dir, "-e", shellJoin(argv)}
	}},
	{"urxvt", func(dir string, argv []string) []string {
		return append([]string{"-cd", dir, "-e"}, argv...)
	}},
	// No working-directory flag: cd in a wrapper shell instead. `exec` keeps the
	// process count down and the signals routed straight to claude.
	{"xterm", cdWrapped},
	{"st", cdWrapped},
	// Generic launchers, last: they resolve to *some* terminal, which beats
	// failing, but they hide which one and so are worth trying only after every
	// emulator we can drive precisely.
	{"xdg-terminal-exec", func(dir string, argv []string) []string {
		return append([]string{"--dir=" + dir, "--"}, argv...)
	}},
	{"x-terminal-emulator", cdWrapped},
}

func cdWrapped(dir string, argv []string) []string {
	return []string{"-e", "sh", "-c", "cd " + shellQuote(dir) + " && exec " + shellJoin(argv)}
}

// spawnResume launches `claude --resume` for s in a new window, detached from
// this process, and returns the name of whatever hosted it.
//
// The window opens in resolveResumeDir's choice; a caller that wants to show
// its note (the cwd was substituted) calls resolveResumeDir itself — it is
// cheap when the cwd exists, which is the only case that repeats.
func spawnResume(s ledger.Session) (string, error) {
	dir, _, err := resolveResumeDir(s)
	if err != nil {
		return "", err
	}
	s.Cwd = dir
	argv := resumeArgv(s)

	// Inside a multiplexer, a new window there is what "new terminal" means —
	// and it is the only option that works over SSH, where no GUI emulator can
	// be reached.
	if os.Getenv("TMUX") != "" {
		if p, err := lookPath("tmux"); err == nil {
			return "tmux", start(p, append([]string{"new-window", "-c", s.Cwd, "--"}, argv...), s.Cwd)
		}
	}
	if os.Getenv("ZELLIJ") != "" {
		if p, err := lookPath("zellij"); err == nil {
			return "zellij", start(p, append([]string{"run", "--cwd", s.Cwd, "--"}, argv...), s.Cwd)
		}
	}

	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return "", fmt.Errorf("no display and no multiplexer — nowhere to open a window")
	}

	spec, ok := terminalSpec()
	if !ok {
		return "", fmt.Errorf("no terminal emulator found; set CLAUDE_LORD_TERMINAL")
	}
	p, err := lookPath(spec.bin)
	if err != nil {
		return "", fmt.Errorf("%s: %w", spec.bin, err)
	}
	return baseName(spec.bin), start(p, spec.args(s.Cwd, argv), s.Cwd)
}

// start runs argv fully detached: its own session, so closing the picker's
// terminal cannot take the spawned window down with it.
func start(bin string, args []string, dir string) error {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// The picker owns the tty; a spawned emulator must not read from or write
	// to it. Its own window is where its output belongs.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if err := cmd.Start(); err != nil {
		return err
	}
	// Reap in the background. Emulators typically outlive the picker and get
	// reparented to init, but a fast failure would otherwise sit as a zombie.
	go cmd.Wait()
	return nil
}

func resumeArgv(s ledger.Session) []string {
	return []string{claudePath(), "--resume", s.SessionID}
}

// claudePath resolves the real binary to an absolute path where possible, since
// some emulators exec argv[0] directly rather than searching $PATH.
func claudePath() string {
	bin := claudefs.ClaudeBinary()
	if !strings.Contains(bin, "/") {
		if p, err := lookPath(bin); err == nil {
			return p
		}
	}
	return bin
}

// terminalSpec picks the emulator to spawn into: an explicit override first,
// then the terminal we are already running inside, then whatever is installed.
func terminalSpec() (termSpec, bool) {
	// CLAUDE_LORD_TERMINAL names a binary. If it is one we know, use its real
	// flags; otherwise fall back to `-e` with a cd wrapper, which is the closest
	// thing to a convention among the rest.
	if name := os.Getenv("CLAUDE_LORD_TERMINAL"); name != "" {
		if spec, ok := specFor(baseName(name)); ok {
			spec.bin = name
			return spec, true
		}
		return termSpec{bin: name, args: cdWrapped}, true
	}
	if name := detectTerminal(); name != "" {
		if spec, ok := specFor(name); ok {
			if _, err := lookPath(spec.bin); err == nil {
				return spec, true
			}
		}
	}
	for _, spec := range termSpecs {
		p, err := lookPath(spec.bin)
		if err != nil {
			continue
		}
		// x-terminal-emulator is a symlink to a real emulator, and its `-e`
		// contract is not honoured by all of them (ptyxis, for one). If we can
		// see through the link to something we know, drive that instead.
		if spec.bin == "x-terminal-emulator" {
			if real, ok := specForLink(p); ok {
				return real, true
			}
		}
		return spec, true
	}
	return termSpec{}, false
}

func specForLink(path string) (termSpec, bool) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return termSpec{}, false
	}
	return specFor(baseName(real))
}

func specFor(bin string) (termSpec, bool) {
	for _, spec := range termSpecs {
		if spec.bin == bin {
			return spec, true
		}
	}
	return termSpec{}, false
}

// detectTerminal names the emulator this process is running under, so the new
// window matches the one the user is already looking at. Each emulator marks
// its children differently; these are the markers they actually set.
func detectTerminal() string {
	switch {
	case os.Getenv("KITTY_WINDOW_ID") != "":
		return "kitty"
	case os.Getenv("WEZTERM_PANE") != "":
		return "wezterm"
	case os.Getenv("ALACRITTY_WINDOW_ID") != "" || os.Getenv("ALACRITTY_SOCKET") != "":
		return "alacritty"
	case os.Getenv("KONSOLE_VERSION") != "":
		return "konsole"
	case os.Getenv("GNOME_TERMINAL_SCREEN") != "" || os.Getenv("GNOME_TERMINAL_SERVICE") != "":
		return "gnome-terminal"
	case os.Getenv("TERMINATOR_UUID") != "":
		return "terminator"
	}
	switch strings.ToLower(os.Getenv("TERM_PROGRAM")) {
	case "ghostty":
		return "ghostty"
	case "wezterm":
		return "wezterm"
	}
	switch os.Getenv("TERM") {
	case "xterm-kitty":
		return "kitty"
	case "alacritty":
		return "alacritty"
	case "foot", "foot-extra":
		return "foot"
	case "xterm-ghostty":
		return "ghostty"
	}
	return ""
}

func shellJoin(argv []string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = shellQuote(a)
	}
	return strings.Join(out, " ")
}

// spawnShell opens the user's shell in dir, in a new window. It is the "let me
// look around before resuming" action, so it needs no session at all.
func spawnShell(dir string) (string, error) {
	if _, err := os.Stat(dir); err != nil {
		return "", fmt.Errorf("directory no longer exists: %s", dir)
	}
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	return spawnIn(dir, []string{sh})
}

// spawnIn runs argv in dir in a new window — a multiplexer window when inside
// one, else a new OS window — and returns the name of whatever hosted it.
// spawnResume predates it and still spells the same steps out inline.
func spawnIn(dir string, argv []string) (string, error) {
	if os.Getenv("TMUX") != "" {
		if p, err := lookPath("tmux"); err == nil {
			return "tmux", start(p, append([]string{"new-window", "-c", dir, "--"}, argv...), dir)
		}
	}
	if os.Getenv("ZELLIJ") != "" {
		if p, err := lookPath("zellij"); err == nil {
			return "zellij", start(p, append([]string{"run", "--cwd", dir, "--"}, argv...), dir)
		}
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return "", fmt.Errorf("no display and no multiplexer — nowhere to open a window")
	}
	spec, ok := terminalSpec()
	if !ok {
		return "", fmt.Errorf("no terminal emulator found; set CLAUDE_LORD_TERMINAL")
	}
	p, err := lookPath(spec.bin)
	if err != nil {
		return "", fmt.Errorf("%s: %w", spec.bin, err)
	}
	return baseName(spec.bin), start(p, spec.args(dir, argv), dir)
}
