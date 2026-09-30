// Package workspace maps directories to the "feature" they belong to, as
// declared by an external workspace tool.
//
// The contract is deliberately a directory layout, not an API, so any tool
// (or a hand-made directory of symlinks) can satisfy it:
//
//	$CLAUDE_LORD_WORKSPACES=/ws/root[:/other/root]
//	/ws/root/<feature>/            one directory per feature
//	/ws/root/<feature>/<member>    symlink -> a checkout/worktree dir
//	/ws/root/<feature>/.marker     optional key=value lines: feature=, task=
//
// Anything else in a workspace directory (plain files, real subdirectories)
// is ignored. With the variable unset, nothing is mapped and nothing is read.
package workspace

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultMarker is the marker file name when CLAUDE_LORD_WORKSPACE_MARKER is
// unset. It is sesh's, because that is the tool this seam was first built for;
// a marker that does not exist is simply not read.
const DefaultMarker = ".sesh"

// Link is what a directory is attached to.
type Link struct {
	Feature   string
	Task      string
	Workspace string // the workspace directory that declared it
}

// Workspace is one feature directory.
type Workspace struct {
	Link
	Members []string // resolved member directories; may no longer exist
}

// Map answers "which feature is this path in".
type Map struct {
	Workspaces []Workspace
	// entries sorted longest path first, so a nested member wins over an
	// enclosing one.
	entries []entry
}

type entry struct {
	path string
	link Link
}

// Dirs returns the configured workspace roots; nil when unset.
func Dirs() []string {
	var out []string
	for _, d := range filepath.SplitList(os.Getenv("CLAUDE_LORD_WORKSPACES")) {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, d)
		}
	}
	return out
}

// Marker returns the marker file name.
func Marker() string {
	if m := os.Getenv("CLAUDE_LORD_WORKSPACE_MARKER"); m != "" {
		return m
	}
	return DefaultMarker
}

// FromEnv loads the configured workspaces. Errors name unreadable roots; the
// map still holds whatever the readable ones declared.
func FromEnv() (*Map, []error) { return Load(Dirs(), Marker()) }

// Load reads every workspace under roots. One directory listing per root plus
// one per workspace — cheap enough to repeat on every scan.
func Load(roots []string, marker string) (*Map, []error) {
	m := &Map{}
	var errs []error
	for _, root := range roots {
		ents, err := os.ReadDir(root)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			if ws, ok := loadOne(filepath.Join(root, e.Name()), e.Name(), marker); ok {
				m.add(ws)
			}
		}
	}
	sort.SliceStable(m.entries, func(i, j int) bool {
		return len(m.entries[i].path) > len(m.entries[j].path)
	})
	return m, errs
}

func loadOne(dir, name, marker string) (Workspace, bool) {
	ws := Workspace{Link: Link{Feature: name, Workspace: dir}}
	if f, err := os.Open(filepath.Join(dir, marker)); err == nil {
		kv := ParseMarker(f)
		f.Close()
		if v := kv["feature"]; v != "" {
			ws.Feature = v
		}
		ws.Task = kv["task"]
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ws, false
	}
	for _, e := range ents {
		if e.Type()&os.ModeSymlink == 0 {
			continue
		}
		if p := resolveLink(filepath.Join(dir, e.Name())); p != "" {
			ws.Members = append(ws.Members, p)
		}
	}
	return ws, true
}

// resolveLink follows a member symlink. A dangling link still names where the
// worktree was, which is exactly what maps the sessions that ran in a
// since-deleted worktree — so fall back to the literal target.
func resolveLink(link string) string {
	if p, err := filepath.EvalSymlinks(link); err == nil {
		return p
	}
	t, err := os.Readlink(link)
	if err != nil {
		return ""
	}
	if !filepath.IsAbs(t) {
		t = filepath.Join(filepath.Dir(link), t)
	}
	return Resolve(t)
}

func (m *Map) add(ws Workspace) {
	m.Workspaces = append(m.Workspaces, ws)
	// The workspace directory itself counts too: a session started there is
	// plainly working on the feature.
	m.entries = append(m.entries, entry{Resolve(ws.Workspace), ws.Link})
	for _, p := range ws.Members {
		m.entries = append(m.entries, entry{p, ws.Link})
	}
}

// Lookup finds the feature containing path, which must already be resolved
// (see Resolve) — comparing a symlinked spelling against a resolved one would
// silently miss.
func (m *Map) Lookup(path string) (Link, bool) {
	if m == nil || path == "" {
		return Link{}, false
	}
	for _, e := range m.entries {
		if Within(path, e.path) {
			return e.link, true
		}
	}
	return Link{}, false
}

// Members returns every member directory of workspaces declaring feature.
func (m *Map) Members(feature string) []string {
	if m == nil || feature == "" {
		return nil
	}
	var out []string
	for _, ws := range m.Workspaces {
		if ws.Feature == feature {
			out = append(out, ws.Members...)
		}
	}
	return out
}

// Within reports whether path is dir or below it. Component-wise, so
// /a/foo-bar is not inside /a/foo.
func Within(path, dir string) bool {
	if dir == "" {
		return false
	}
	if path == dir || dir == "/" {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// Resolve canonicalises a path for comparison: symlinks evaluated when it
// exists, merely cleaned when it does not (a deleted worktree has no
// symlinks left to evaluate, and its recorded spelling is all there is).
func Resolve(p string) string {
	if p == "" {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	// The directory may be gone while a parent is still symlinked (e.g. a
	// home under /var/home); resolve the longest existing prefix.
	clean := filepath.Clean(p)
	dir, rest := clean, ""
	for dir != "/" && dir != "." {
		parent, base := filepath.Dir(dir), filepath.Base(dir)
		rest = filepath.Join(base, rest)
		dir = parent
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
	}
	return clean
}

// ParseMarker reads key=value lines. Blank lines and #-comments are skipped;
// repeated keys keep the first value (member= lines repeat, and nothing here
// reads them).
func ParseMarker(r io.Reader) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if _, seen := out[k]; !seen && k != "" {
			out[k] = v
		}
	}
	return out
}
