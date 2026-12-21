// Package sandbox runs untrusted agent commands.
//
// A sandbox owns one host directory, its workspace, which is the only part
// of the host the sandboxed process can see. The lifecycle is:
//
//	create -> stage inputs -> run (streaming output, with a timeout)
//	       -> collect artifacts -> destroy
//
// The workspace is written by the untrusted process, so every host-side read
// or write into it goes through ResolveInside. A symlink the process planted
// (say `report.md -> /etc/shadow`) must never make the host read or
// overwrite a file outside the workspace.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aadarshkt/agent-orch/backend/internal/fsutil"
)

// Error is a sandbox refusing an unsafe request: a path escaping the
// workspace, a dangerous mount.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, args ...any) error {
	return &Error{fmt.Sprintf(format, args...)}
}

// ErrTimeout is returned by Run when the command ran past its timeout. The
// process has been stopped by then.
var ErrTimeout = errors.New("sandbox timed out")

type Result struct {
	ExitCode int
	Output   string
}

// Executor runs commands in a sandbox. Graders only need this much.
type Executor interface {
	// Run runs command in the sandbox, calling onOutput (when not nil) with
	// each non-empty output line, stdout and stderr interleaved. A timeout of
	// 0 means none. After the timeout it stops the process and returns an
	// error wrapping ErrTimeout.
	Run(ctx context.Context, command []string, timeout time.Duration, onOutput func(line string)) (Result, error)
}

// Sandbox is one prepared sandbox around its workspace.
type Sandbox interface {
	Executor
	// Dir is the host path of the workspace.
	Dir() string
	Stage(source, dest string) (string, error)
	StageBytes(dest string, content []byte) (string, error)
	Collect(patterns []string) ([]string, error)
	// Destroy stops and removes the sandbox. Safe to call more than once.
	Destroy(ctx context.Context) error
	// Purge deletes the workspace and everything the sandboxed process left
	// in it. Call it after Destroy, once the outputs are collected.
	Purge(ctx context.Context) error
}

// CreateOptions describes a sandbox to prepare.
type CreateOptions struct {
	// Workspace is a host directory the sandbox fully owns. Create wipes it.
	Workspace string
	Image     string
	// EnvFile must live outside Workspace: the sandboxed process can read
	// everything inside it.
	EnvFile  string
	Limits   ResourceLimits
	NameHint string
	Platform string
	// Network names the network the sandbox joins; "" means no network at
	// all.
	Network string
	// OCIRuntime selects the container runtime, e.g. "runsc" for gVisor.
	OCIRuntime string
	// Labels tag the sandbox so a restarted runner can find and remove the
	// ones it left behind.
	Labels map[string]string
}

// ResourceLimits left empty fall back to the provider's defaults.
type ResourceLimits struct {
	CPUs   string
	Memory string
	Pids   int
}

type Provider interface {
	Create(opts CreateOptions) (Sandbox, error)
}

// Labelled is a sandbox found by its labels.
type Labelled struct {
	Name   string
	Labels map[string]string
}

// Reaper is implemented by providers that can find and remove sandboxes by
// label, so a restarted runner can clean up the ones it left behind.
type Reaper interface {
	// ListLabelled returns every sandbox (running or not) carrying all of
	// labels.
	ListLabelled(ctx context.Context, labels map[string]string) ([]Labelled, error)
	// Remove stops and removes a sandbox by name.
	Remove(ctx context.Context, name string) error
}

// ResolveInside joins relative onto root, refusing any result that resolves
// outside it (see fsutil.ResolveInside).
func ResolveInside(root, relative string) (string, error) {
	target, err := fsutil.ResolveInside(root, relative)
	if errors.Is(err, fsutil.ErrEscapes) {
		return "", errorf("path escapes the workspace: %q", relative)
	}
	return target, err
}

// Workspace is the host side of a sandbox's workspace directory.
type Workspace struct {
	Root string
}

func (w *Workspace) Dir() string { return w.Root }

// Stage copies a host file or directory into the workspace at dest and
// returns the host path it landed at.
func (w *Workspace) Stage(source, dest string) (string, error) {
	target, err := ResolveInside(w.Root, dest)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	info, err := os.Stat(source)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		err = fsutil.CopyTree(source, target)
	} else {
		err = fsutil.CopyFile(source, target)
	}
	return target, err
}

// StageBytes writes content to dest inside the workspace and returns the
// host path.
func (w *Workspace) StageBytes(dest string, content []byte) (string, error) {
	target, err := ResolveInside(w.Root, dest)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	// Replace rather than write through: an existing entry may be a link.
	if err := fsutil.RemoveIfFileOrLink(target); err != nil {
		return "", err
	}
	return target, os.WriteFile(target, content, 0o644)
}

// Collect returns host paths of workspace files matching the globs; see
// CollectFiles.
func (w *Workspace) Collect(patterns []string) ([]string, error) {
	return CollectFiles(w.Root, patterns)
}

// CollectFiles returns host paths of workspace files matching the globs, in
// a stable order. Patterns are slash-separated and relative to the
// workspace; `**` matches any number of directories, and wildcards don't
// match names starting with "." (as in Python's glob).
//
// Matches that resolve outside the workspace are dropped. Call this only
// after the sandboxed process has stopped, so nothing can swap a file for a
// link between the check and the read.
func CollectFiles(workspace string, patterns []string) ([]string, error) {
	realRoot, err := fsutil.Realpath(workspace)
	if err != nil {
		return nil, err
	}
	var found []string
	seen := map[string]bool{}
	for _, pattern := range patterns {
		pattern = strings.ReplaceAll(pattern, "\\", "/")
		if strings.HasPrefix(pattern, "/") || containsSegment(pattern, "..") {
			continue
		}
		matches, err := glob(workspace, pattern)
		if err != nil {
			return nil, err
		}
		for _, p := range matches {
			real, err := fsutil.Realpath(p)
			if err != nil || !strings.HasPrefix(real, realRoot+"/") {
				continue
			}
			if info, err := os.Stat(real); err != nil || !info.Mode().IsRegular() {
				continue
			}
			if !seen[p] {
				seen[p] = true
				found = append(found, p)
			}
		}
	}
	return found, nil
}

func containsSegment(pattern, segment string) bool {
	for _, part := range strings.Split(pattern, "/") {
		if part == segment {
			return true
		}
	}
	return false
}

// glob returns paths under root matching pattern, sorted. It walks only the
// part of the tree below the pattern's literal prefix and never follows
// symlinked directories.
func glob(root, pattern string) ([]string, error) {
	segments := strings.Split(strings.Trim(pattern, "/"), "/")
	literal := 0
	for literal < len(segments) && !hasMagic(segments[literal]) {
		literal++
	}
	base := filepath.Join(append([]string{root}, segments[:literal]...)...)
	rest := segments[literal:]

	if len(rest) == 0 {
		if _, err := os.Lstat(base); err != nil {
			return nil, nil
		}
		return []string{base}, nil
	}
	var matches []string
	err := filepath.WalkDir(base, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable or missing: no matches there
		}
		rel, err := filepath.Rel(base, p)
		if err != nil || rel == "." {
			return nil
		}
		if matchSegments(rest, strings.Split(filepath.ToSlash(rel), "/")) {
			matches = append(matches, p)
		}
		return nil
	})
	sort.Strings(matches)
	return matches, err
}

func hasMagic(segment string) bool {
	return strings.ContainsAny(segment, "*?[")
}

func matchSegments(pattern, name []string) bool {
	if len(pattern) == 0 {
		return len(name) == 0
	}
	if pattern[0] == "**" {
		if matchSegments(pattern[1:], name) {
			return true
		}
		return len(name) > 0 && !strings.HasPrefix(name[0], ".") && matchSegments(pattern, name[1:])
	}
	if len(name) == 0 {
		return false
	}
	if strings.HasPrefix(name[0], ".") && hasMagic(pattern[0]) && !strings.HasPrefix(pattern[0], ".") {
		return false
	}
	ok, err := path.Match(pattern[0], name[0])
	return err == nil && ok && matchSegments(pattern[1:], name[1:])
}
