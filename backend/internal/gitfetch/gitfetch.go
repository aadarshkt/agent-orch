// Package gitfetch materializes a config.Source: a repo checked out at a ref
// (branch, tag or sha) into a cache, then copied out of it.
//
// Private GitHub repos: when GITHUB_TOKEN is set, https://github.com fetches
// send it as an Authorization header passed through git's GIT_CONFIG_*
// environment variables. It never lands in argv, the remote URL or
// .git/config, so the checkout (whose .git is copied into the sandbox)
// carries no secret. Without a token, the host git client's own credentials
// apply.
package gitfetch

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/fsutil"
)

const githubTokenEnv = "GITHUB_TOKEN"

// RepoName is a short, filesystem-safe name for a repo URL.
func RepoName(repo string) string {
	name := strings.TrimRight(repo, "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSuffix(name, ".git")
	if name == "" {
		return "repo"
	}
	return name
}

// ResolveSource materializes source at dest and returns dest.
//
// The repo is checked out at source.Ref (cached under cacheRoot keyed by
// repo@ref, so repeated resolves are cheap). Then:
//
//   - Path == ""     -> the whole checkout is copied to dest
//   - Path is a dir  -> its contents are copied to dest
//   - Path is a file -> copied to dest (dest is the file path)
//
// Symlinks in the checkout are copied as links, and Path must stay inside
// the checkout, so a repo can't make the host copy its own files into a
// sandbox. A missing Path is an error wrapping fs.ErrNotExist.
func ResolveSource(source config.Source, dest, cacheRoot string) (string, error) {
	checkout, err := checkoutCached(source.Repo, source.Ref, cacheRoot)
	if err != nil {
		return "", err
	}
	if source.Path == "" {
		if err := fsutil.CopyTree(checkout, dest); err != nil {
			return "", err
		}
		if source.Isolated {
			if err := isolate(dest, source.Ref); err != nil {
				return "", fmt.Errorf("isolate %s at ref %q: %w", source.Repo, source.Ref, err)
			}
		}
		return dest, nil
	}

	src, err := fsutil.ResolveInside(checkout, source.Path)
	if err != nil {
		return "", fmt.Errorf("%q in %s at ref %q: %w", source.Path, source.Repo, source.Ref, err)
	}
	info, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("%q not found in %s at ref %q: %w", source.Path, source.Repo, source.Ref, fs.ErrNotExist)
	}
	if info.IsDir() {
		return dest, fsutil.CopyTree(src, dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	return dest, fsutil.CopyFile(src, dest)
}

// isolate replaces dir's .git with a fresh repository holding one commit of
// the tree as it is, then checks that exactly one commit is reachable. The
// cache's .git may hold every later commit (a full fetch is the fallback
// for refs a shallow fetch can't name), and the sandbox must not see them.
func isolate(dir, ref string) error {
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		return err
	}
	if err := git(dir, "init", "-q"); err != nil {
		return err
	}
	// -f: the snapshot is the tree as checked out, ignored files included
	// (a repo's .gitignore can't hide part of it from the commit).
	if err := git(dir, "add", "-A", "-f"); err != nil {
		return err
	}
	if err := snapshotGit(dir, "commit", "-q", "--allow-empty", "--no-verify", "-m", "snapshot of "+ref); err != nil {
		return err
	}
	out, err := gitOutput(dir, "rev-list", "--all", "--count")
	if err != nil {
		return err
	}
	if out != "1" {
		return fmt.Errorf("expected exactly one reachable commit, found %s", out)
	}
	return nil
}

// snapshotGit runs git with a fixed identity and dates, so the snapshot
// commit doesn't depend on the host's git config or clock.
func snapshotGit(dir string, args ...string) error {
	full := append([]string{
		"-c", "user.name=agent-orch", "-c", "user.email=agent-orch@localhost",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null",
	}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(""),
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv("")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ── internals ────────────────────────────────────────────────────────────

var checkoutLocks sync.Map // cache key -> *sync.Mutex

func checkoutCached(repo, ref, cacheRoot string) (string, error) {
	sum := sha1.Sum([]byte(repo + "@" + ref))
	key := hex.EncodeToString(sum[:])[:16]
	path := filepath.Join(cacheRoot, key)
	marker := filepath.Join(path, ".agent-orch-ready")

	if fileExists(marker) {
		return path, nil
	}
	lock, _ := checkoutLocks.LoadOrStore(key, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	// Re-check inside the lock: another goroutine may have finished it.
	if fileExists(marker) {
		return path, nil
	}
	if err := os.RemoveAll(path); err != nil {
		return "", err
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return "", err
	}
	if err := cloneAtRef(repo, ref, path); err != nil {
		os.RemoveAll(path)
		return "", err
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		os.RemoveAll(path)
		return "", err
	}
	return path, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// cloneAtRef inits an empty repo and fetches and checks out ref.
func cloneAtRef(repo, ref, dest string) error {
	if err := git(dest, "init", "-q"); err != nil {
		return err
	}
	if err := git(dest, "remote", "add", "origin", repo); err != nil {
		return err
	}
	// Works for branches and tags; some servers also allow a sha.
	err := git(dest, "fetch", "--depth", "1", "origin", ref)
	if err == nil {
		err = git(dest, "checkout", "-q", "FETCH_HEAD")
	}
	var gitErr *GitError
	if errors.As(err, &gitErr) {
		// Fallback: full fetch, then check out the ref directly (handles shas).
		if err := git(dest, "fetch", "-q", "origin"); err != nil {
			return err
		}
		return git(dest, "checkout", "-q", ref)
	}
	return err
}

// GitError is a git command that failed, with its stderr (token redacted).
type GitError struct {
	ExitCode int
	Message  string
}

func (e *GitError) Error() string { return e.Message }

func git(dir string, args ...string) error {
	token := os.Getenv(githubTokenEnv)
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv(token)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return err // nil, or git couldn't start at all
	}
	msg := strings.TrimSpace(stderr.String())
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "***")
	}
	hint := ""
	if token == "" && containsAny(msg, "could not read Username", "Authentication failed", "Repository not found") {
		hint = " (private repo? set " + githubTokenEnv + ")"
	}
	code := exitErr.ExitCode()
	return &GitError{code, fmt.Sprintf("git %s failed (%d): %s%s", args[0], code, msg, hint)}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// gitEnv is the environment for git commands: no credential prompts, and
// the token (if any) as an extra header for github.com only.
func gitEnv(token string) []string {
	env := os.Environ()
	// Fail fast instead of hanging on a credential prompt nobody can answer.
	env = append(env, "GIT_TERMINAL_PROMPT=0")
	if token != "" {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
		env = append(env,
			"GIT_CONFIG_COUNT="+strconv.Itoa(n+1),
			fmt.Sprintf("GIT_CONFIG_KEY_%d=http.https://github.com/.extraheader", n),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=AUTHORIZATION: basic %s", n, basic),
		)
	}
	return env
}
