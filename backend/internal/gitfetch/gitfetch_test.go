package gitfetch

// Uses a local temp git repo as the origin: no network required.

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

type origin struct {
	tmp, dir, cache, sha string
}

func newOrigin(t *testing.T) *origin {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required")
	}
	tmp := t.TempDir()
	o := &origin{tmp: tmp, dir: filepath.Join(tmp, "origin"), cache: filepath.Join(tmp, "cache")}
	write(t, filepath.Join(o.dir, "review.md"), "prompt body\n")
	write(t, filepath.Join(o.dir, "Skills", "CodeReviewAgent", "SKILL.md"), "skill body\n")
	run(t, o.dir, "init", "-q")
	run(t, o.dir, "config", "user.email", "a@b.c")
	run(t, o.dir, "config", "user.name", "test")
	run(t, o.dir, "add", "-A")
	run(t, o.dir, "commit", "-q", "-m", "init")
	run(t, o.dir, "branch", "-M", "main")
	run(t, o.dir, "tag", "v1")
	o.sha = run(t, o.dir, "rev-parse", "HEAD")
	return o
}

func (o *origin) resolve(t *testing.T, path, destName, ref string) (string, error) {
	t.Helper()
	return ResolveSource(config.Source{Repo: o.dir, Ref: ref, Path: path}, filepath.Join(o.tmp, destName), o.cache)
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func TestWholeRepoByBranchTagAndSha(t *testing.T) {
	o := newOrigin(t)
	for _, ref := range []string{"main", "v1", o.sha} {
		dest, err := o.resolve(t, "", "out-"+ref, ref)
		if err != nil {
			t.Fatalf("ref %s: %v", ref, err)
		}
		if !isFile(filepath.Join(dest, "review.md")) {
			t.Fatalf("ref %s: review.md missing", ref)
		}
		if info, err := os.Stat(filepath.Join(dest, ".git")); err != nil || !info.IsDir() {
			t.Fatalf("ref %s: .git missing", ref)
		}
	}
}

func TestSingleFilePath(t *testing.T) {
	o := newOrigin(t)
	dest, err := o.resolve(t, "review.md", "out-file", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !strings.Contains(string(got), "prompt body") {
		t.Fatalf("content = %q", got)
	}
}

func TestDirectoryPath(t *testing.T) {
	o := newOrigin(t)
	dest, err := o.resolve(t, "Skills/CodeReviewAgent", "out-dir", "main")
	if err != nil || !isFile(filepath.Join(dest, "SKILL.md")) {
		t.Fatalf("dest = %s, err = %v", dest, err)
	}
}

func TestMissingPathIsNotExist(t *testing.T) {
	o := newOrigin(t)
	if _, err := o.resolve(t, "does/not/exist.md", "out-missing", "main"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want fs.ErrNotExist", err)
	}
}

func TestPathCannotLeaveTheCheckout(t *testing.T) {
	o := newOrigin(t)
	if _, err := o.resolve(t, "../../etc", "out-escape", "main"); err == nil {
		t.Fatal("a path outside the checkout must be refused")
	}
}

func TestSymlinksAreCopiedAsLinks(t *testing.T) {
	o := newOrigin(t)
	secret := filepath.Join(o.tmp, "host-secret")
	write(t, secret, "host data")
	if err := os.Symlink(secret, filepath.Join(o.dir, "leak")); err != nil {
		t.Fatal(err)
	}
	run(t, o.dir, "add", "-A")
	run(t, o.dir, "commit", "-q", "-m", "link")
	dest, err := o.resolve(t, "", "out-link", "main")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(dest, "leak"))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("leak should stay a link, got %v (%v)", info, err)
	}
}

func TestCacheIsReused(t *testing.T) {
	o := newOrigin(t)
	if _, err := o.resolve(t, "", "out-cache-1", "main"); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadDir(o.cache)
	if len(first) != 1 {
		t.Fatalf("cache entries = %v", first)
	}
	if _, err := o.resolve(t, "", "out-cache-2", "main"); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadDir(o.cache)
	if len(second) != 1 || second[0].Name() != first[0].Name() {
		t.Fatalf("cache entries = %v", second)
	}
}

func envValue(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- { // last one wins, as in exec.Cmd
		if k, v, ok := strings.Cut(env[i], "="); ok && k == name {
			return v, true
		}
	}
	return "", false
}

func TestNoTokenNoHeader(t *testing.T) {
	env := gitEnv("")
	if v, _ := envValue(env, "GIT_TERMINAL_PROMPT"); v != "0" {
		t.Fatal("prompts must be off")
	}
	if slices.ContainsFunc(env, func(kv string) bool { return strings.Contains(kv, "extraheader") }) {
		t.Fatal("no token means no header")
	}
}

func TestTokenSentAsGithubHeader(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "")
	os.Unsetenv("GIT_CONFIG_COUNT")
	env := gitEnv("tok123")
	count, _ := envValue(env, "GIT_CONFIG_COUNT")
	key, _ := envValue(env, "GIT_CONFIG_KEY_0")
	value, _ := envValue(env, "GIT_CONFIG_VALUE_0")
	if count != "1" || key != "http.https://github.com/.extraheader" {
		t.Fatalf("count = %q, key = %q", count, key)
	}
	if !strings.HasPrefix(value, "AUTHORIZATION: basic ") || strings.Contains(value, "tok123") {
		t.Fatalf("value = %q", value)
	}
}

func TestTokenNotPersistedInCheckout(t *testing.T) {
	o := newOrigin(t)
	t.Setenv(githubTokenEnv, "secret-token-xyz")
	dest, err := o.resolve(t, "", "out-token", "main")
	if err != nil {
		t.Fatal(err)
	}
	if cfg, _ := os.ReadFile(filepath.Join(dest, ".git", "config")); strings.Contains(string(cfg), "secret-token-xyz") {
		t.Fatal("token written to .git/config")
	}
}

func TestFailureReportsStderrAndRedacts(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required")
	}
	tmp := t.TempDir()
	t.Setenv(githubTokenEnv, "secret-token-xyz")
	_, err := ResolveSource(config.Source{Repo: filepath.Join(tmp, "nope"), Ref: "main"},
		filepath.Join(tmp, "out"), filepath.Join(tmp, "c"))
	var gitErr *GitError
	if !errors.As(err, &gitErr) {
		t.Fatalf("err = %v, want a GitError", err)
	}
	if !strings.Contains(err.Error(), "git fetch failed") || strings.Contains(err.Error(), "secret-token-xyz") {
		t.Fatalf("message = %q", err)
	}
}

func TestRepoName(t *testing.T) {
	cases := map[string]string{
		"https://gitlab.example.com/eco/app.git": "app",
		"https://gitlab.example.com/eco/app/":    "app",
		"":                                       "repo",
	}
	for in, want := range cases {
		if got := RepoName(in); got != want {
			t.Errorf("RepoName(%q) = %q, want %q", in, got, want)
		}
	}
}

// An isolated checkout of an old commit must not carry the later ones: a
// benchmark's fix commit would otherwise be one `git log --all` away.
func TestIsolateHidesLaterCommits(t *testing.T) {
	o := newOrigin(t)
	old := o.sha
	write(t, filepath.Join(o.dir, "review.md"), "the fix\n")
	run(t, o.dir, "commit", "-q", "-am", "fix the bug")
	fix := run(t, o.dir, "rev-parse", "HEAD")

	// A full clone checked out at the old commit, as the fallback fetch
	// leaves the cache: the fix is reachable.
	dest := filepath.Join(o.tmp, "full")
	run(t, o.tmp, "clone", "-q", o.dir, dest)
	run(t, dest, "checkout", "-q", old)
	if !strings.Contains(run(t, dest, "rev-list", "--all"), fix) {
		t.Fatal("setup: the full clone should reach the fix commit")
	}

	if err := isolate(dest, old); err != nil {
		t.Fatal(err)
	}
	all := run(t, dest, "rev-list", "--all")
	if strings.Contains(all, fix) || strings.Contains(all, old) || strings.Contains(all, "\n") {
		t.Fatalf("isolated checkout reaches other commits:\n%s", all)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "review.md")); string(got) != "prompt body\n" {
		t.Fatalf("isolated checkout has the wrong tree: review.md = %q", got)
	}
	if status := run(t, dest, "status", "--porcelain"); status != "" {
		t.Fatalf("the snapshot should match the tree, got changes:\n%s", status)
	}
}

func TestResolveIsolatedHasOneCommit(t *testing.T) {
	o := newOrigin(t)
	write(t, filepath.Join(o.dir, "review.md"), "the fix\n")
	run(t, o.dir, "commit", "-q", "-am", "fix the bug")

	dest, err := ResolveSource(config.Source{Repo: o.dir, Ref: o.sha, Isolated: true}, filepath.Join(o.tmp, "isolated"), o.cache)
	if err != nil {
		t.Fatal(err)
	}
	if n := run(t, dest, "rev-list", "--all", "--count"); n != "1" {
		t.Fatalf("isolated checkout reaches %s commits, want 1", n)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "review.md")); string(got) != "prompt body\n" {
		t.Fatalf("review.md = %q, want the old commit's", got)
	}
}
