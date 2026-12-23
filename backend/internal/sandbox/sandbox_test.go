package sandbox

// No Docker needed: a stand-in `docker` script records its arguments and
// plays the container, writing into the mounted workspace the way an agent
// would.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aadarshkt/agent-orch/backend/internal/fsutil"
)

// fakeDocker behaves like `docker`: it logs each invocation, and for `run`
// acts as the container. The FAKE_* variables pick what the "container" does.
const fakeDocker = `#!/bin/bash
echo "$*" >> "$FAKE_DOCKER_LOG"
[ "$1" = "run" ] || exit 0
ws=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-v" ]; then ws="${a%%:/workspace}"; fi
  prev="$a"
done
case "$*" in *"rm -rf /workspace/"*) chmod -R u+rwx "$ws"; exit 0;; esac
echo "line one"
echo "line two" >&2
if [ -n "$FAKE_WRITE" ]; then
  mkdir -p "$ws/out"
  echo "# report" > "$ws/out/report.md"
fi
# exec, like the real client: killing it leaves nothing holding the pipe.
[ -n "$FAKE_SLEEP" ] && exec sleep "$FAKE_SLEEP"
exit "${FAKE_EXIT:-0}"
`

type fixture struct {
	tmp       string
	log       string
	provider  *DockerProvider
	workspace string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	tmp := t.TempDir()
	docker := filepath.Join(tmp, "docker")
	if err := os.WriteFile(docker, []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(tmp, "docker.log")
	t.Setenv("FAKE_DOCKER_LOG", log)
	return &fixture{
		tmp:       tmp,
		log:       log,
		provider:  &DockerProvider{DockerBin: docker},
		workspace: filepath.Join(tmp, "ws", "node"),
	}
}

func (f *fixture) create(t *testing.T, opts CreateOptions) *DockerSandbox {
	t.Helper()
	if opts.Workspace == "" {
		opts.Workspace = f.workspace
	}
	if opts.Image == "" {
		opts.Image = "img:1"
	}
	sb, err := f.provider.Create(opts)
	if err != nil {
		t.Fatal(err)
	}
	return sb.(*DockerSandbox)
}

func (f *fixture) calls(t *testing.T) [][]string {
	t.Helper()
	raw, err := os.ReadFile(f.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		calls = append(calls, strings.Fields(line))
	}
	return calls
}

func runArgs(t *testing.T, sb *DockerSandbox, command ...string) []string {
	t.Helper()
	args, err := sb.RunArgs(command)
	if err != nil {
		t.Fatal(err)
	}
	return args
}

func after(args []string, flag string) string {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return ""
	}
	return args[i+1]
}

func unsetEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Setenv(name, "") // restores the old value after the test
		os.Unsetenv(name)
	}
}

// ── docker run arguments ─────────────────────────────────────────────────

func TestHardeningFlags(t *testing.T) {
	unsetEnv(t, "SANDBOX_NO_NEW_PRIVILEGES")
	f := setup(t)
	args := runArgs(t, f.create(t, CreateOptions{}), "run", "--fast")
	for _, want := range []string{"--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=256"} {
		if !slices.Contains(args, want) {
			t.Errorf("missing %s in %v", want, args)
		}
	}
	if slices.Contains(args, "--privileged") {
		t.Error("--privileged must never appear")
	}
}

func TestNoNewPrivilegesOptOut(t *testing.T) {
	const flag = "--security-opt=no-new-privileges"
	f := setup(t)
	for value, want := range map[string]bool{"": true, "true": true, "0": true, "false": false} {
		t.Setenv("SANDBOX_NO_NEW_PRIVILEGES", value)
		args := runArgs(t, f.create(t, CreateOptions{}), "run")
		if got := slices.Contains(args, flag); got != want {
			t.Errorf("SANDBOX_NO_NEW_PRIVILEGES=%q: flag present = %v, want %v", value, got, want)
		}
		if !slices.Contains(args, "--cap-drop=ALL") {
			t.Errorf("SANDBOX_NO_NEW_PRIVILEGES=%q lost --cap-drop=ALL", value)
		}
	}
}

func TestResourceLimitsFromRuntime(t *testing.T) {
	f := setup(t)
	args := runArgs(t, f.create(t, CreateOptions{Limits: ResourceLimits{CPUs: "1.5", Memory: "512m", Pids: 64}}), "run")
	if after(args, "--cpus") != "1.5" || after(args, "--memory") != "512m" {
		t.Fatalf("limits not applied: %v", args)
	}
	// No swap on top of the memory limit.
	if after(args, "--memory-swap") != "512m" || !slices.Contains(args, "--pids-limit=64") {
		t.Fatalf("swap or pids not applied: %v", args)
	}
}

func TestDefaultLimitsAlwaysApply(t *testing.T) {
	f := setup(t)
	args := runArgs(t, f.create(t, CreateOptions{}), "run")
	if after(args, "--cpus") == "" || after(args, "--memory") == "" {
		t.Fatalf("defaults missing: %v", args)
	}
}

func TestOnlyTheWorkspaceIsMounted(t *testing.T) {
	f := setup(t)
	args := runArgs(t, f.create(t, CreateOptions{}), "run")
	var mounts []string
	for i, a := range args {
		if a == "-v" || a == "--volume" || a == "--mount" {
			mounts = append(mounts, args[i+1])
		}
	}
	if !reflect.DeepEqual(mounts, []string{f.workspace + ":/workspace"}) {
		t.Fatalf("mounts = %v", mounts)
	}
	for _, a := range args {
		if strings.Contains(a, "docker.sock") {
			t.Fatalf("socket in args: %v", args)
		}
	}
	if after(args, "-w") != "/workspace" {
		t.Fatalf("workdir = %q", after(args, "-w"))
	}
}

func TestEnvFileNotDashE(t *testing.T) {
	f := setup(t)
	// Beside the workspace, never in it: the sandbox can read the workspace.
	envFile := filepath.Join(filepath.Dir(f.workspace), "secrets", "env")
	args := runArgs(t, f.create(t, CreateOptions{EnvFile: envFile}), "run")
	if after(args, "--env-file") != envFile || slices.Contains(args, "-e") {
		t.Fatalf("env file not passed safely: %v", args)
	}
}

func TestNamedAndRemovedOnExit(t *testing.T) {
	f := setup(t)
	sb := f.create(t, CreateOptions{NameHint: "abc12345-coder"})
	args := runArgs(t, sb, "run", "--fast")
	if !slices.Contains(args, "--rm") || after(args, "--name") != sb.Name {
		t.Fatalf("args = %v", args)
	}
	if !strings.HasPrefix(sb.Name, "agent-orch-abc12345-coder-") {
		t.Fatalf("name = %q", sb.Name)
	}
	if tail := args[len(args)-3:]; !reflect.DeepEqual(tail, []string{"img:1", "run", "--fast"}) {
		t.Fatalf("tail = %v", tail)
	}
}

func TestOverridesEntrypointWhenCommandPresent(t *testing.T) {
	f := setup(t)
	sb := f.create(t, CreateOptions{})
	args := runArgs(t, sb, "sh", "-lc", "echo hi")
	i := slices.Index(args, "--entrypoint")
	if i < 0 || args[i+1] != "" || i > slices.Index(args, "img:1") {
		t.Fatalf("entrypoint not overridden before the image: %v", args)
	}
	if slices.Contains(runArgs(t, sb), "--entrypoint") {
		t.Fatal("no command must keep the image's entrypoint")
	}
}

func TestNoPlatformByDefault(t *testing.T) {
	f := setup(t)
	unsetEnv(t, "SANDBOX_PLATFORM", "DOCKER_DEFAULT_PLATFORM")
	if args := runArgs(t, f.create(t, CreateOptions{}), "run"); slices.Contains(args, "--platform") {
		t.Fatalf("unexpected platform: %v", args)
	}
}

func TestPlatformFromRuntime(t *testing.T) {
	f := setup(t)
	args := runArgs(t, f.create(t, CreateOptions{Platform: "linux/amd64"}), "run")
	if after(args, "--platform") != "linux/amd64" || slices.Index(args, "--platform") > slices.Index(args, "img:1") {
		t.Fatalf("args = %v", args)
	}
}

func TestPlatformFromEnv(t *testing.T) {
	f := setup(t)
	unsetEnv(t, "SANDBOX_PLATFORM")
	t.Setenv("DOCKER_DEFAULT_PLATFORM", "linux/amd64")
	if got := after(runArgs(t, f.create(t, CreateOptions{}), "run"), "--platform"); got != "linux/amd64" {
		t.Fatalf("platform = %q", got)
	}
	t.Setenv("SANDBOX_PLATFORM", "linux/arm64")
	if got := after(runArgs(t, f.create(t, CreateOptions{}), "run"), "--platform"); got != "linux/arm64" {
		t.Fatalf("SANDBOX_PLATFORM should win, got %q", got)
	}
}

func TestContainerNameIsSanitized(t *testing.T) {
	f := setup(t)
	sb := f.create(t, CreateOptions{NameHint: "t/1 node;rm -rf"})
	if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`).MatchString(sb.Name) {
		t.Fatalf("name = %q", sb.Name)
	}
}

// ── the Docker socket ────────────────────────────────────────────────────

func TestRefusesSocketAndItsParents(t *testing.T) {
	for _, path := range []string{"/var/run/docker.sock", "/var/run", "/var", "/run", "/"} {
		var sbErr *Error
		if err := CheckMountSource(path); !errors.As(err, &sbErr) {
			t.Errorf("CheckMountSource(%s) = %v, want a refusal", path, err)
		}
	}
}

func TestRefusesDockerHostSocket(t *testing.T) {
	f := setup(t)
	sockDir := filepath.Join(f.tmp, "sockdir")
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_HOST", "unix://"+sockDir+"/docker.sock")
	if err := CheckMountSource(sockDir); err == nil {
		t.Fatal("DOCKER_HOST socket directory must be refused")
	}
	if _, err := f.provider.Create(CreateOptions{Workspace: sockDir, Image: "img:1"}); err == nil {
		t.Fatal("Create must refuse it too")
	}
}

func TestOrdinaryWorkspaceIsFine(t *testing.T) {
	f := setup(t)
	if err := CheckMountSource(f.workspace); err != nil {
		t.Fatal(err)
	}
}

// ── running ──────────────────────────────────────────────────────────────

func TestStreamsOutputAndReturnsExitCode(t *testing.T) {
	f := setup(t)
	sb := f.create(t, CreateOptions{})
	var seen []string
	result, err := sb.Run(context.Background(), []string{"go"}, 10*time.Second, func(line string) { seen = append(seen, line) })
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 0 || result.Output != "line one\nline two" {
		t.Fatalf("result = %+v", result)
	}
	if !reflect.DeepEqual(seen, []string{"line one", "line two"}) {
		t.Fatalf("seen = %v", seen)
	}
	if call := f.calls(t)[0]; !reflect.DeepEqual(call[:2], []string{"run", "--rm"}) {
		t.Fatalf("call = %v", call)
	}
}

func TestNonzeroExit(t *testing.T) {
	f := setup(t)
	t.Setenv("FAKE_EXIT", "3")
	result, err := f.create(t, CreateOptions{}).Run(context.Background(), nil, 10*time.Second, nil)
	if err != nil || result.ExitCode != 3 {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}

func TestTimeoutRemovesTheContainer(t *testing.T) {
	f := setup(t)
	t.Setenv("FAKE_SLEEP", "5")
	sb := f.create(t, CreateOptions{})
	start := time.Now()
	_, err := sb.Run(context.Background(), nil, 300*time.Millisecond, nil)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("Run waited for the process instead of stopping it")
	}
	// Killing the client isn't enough; the container itself must go.
	if !slices.ContainsFunc(f.calls(t), func(c []string) bool {
		return reflect.DeepEqual(c, []string{"rm", "-f", sb.Name})
	}) {
		t.Fatalf("calls = %v", f.calls(t))
	}
}

func TestDestroyIsIdempotent(t *testing.T) {
	f := setup(t)
	sb := f.create(t, CreateOptions{})
	_ = sb.Destroy(context.Background())
	_ = sb.Destroy(context.Background())
	want := [][]string{{"rm", "-f", sb.Name}, {"rm", "-f", sb.Name}}
	if got := f.calls(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v", got)
	}
}

// An agent running as root leaves directories the runner's user can't empty.
// A read-only directory fails the same way without needing root.
func TestUndeletableWorkspacesAreWipedInAContainer(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can delete anything")
	}
	lock := func(f *fixture) {
		dir := filepath.Join(f.workspace, "repo", "agent-made")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}
	wiped := func(f *fixture) {
		t.Helper()
		calls := f.calls(t)
		if len(calls) != 1 || !slices.Contains(calls[0], "--cap-drop=ALL") || after(calls[0], "--network") != "none" {
			t.Fatalf("calls = %v, want one hardened, offline wipe", calls)
		}
	}

	t.Run("purge", func(t *testing.T) {
		f := setup(t)
		sb := f.create(t, CreateOptions{})
		lock(f)
		if err := sb.Purge(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(f.workspace); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("workspace still there: %v", err)
		}
		wiped(f)
	})
	t.Run("retry", func(t *testing.T) {
		f := setup(t)
		lock(f)
		f.create(t, CreateOptions{})
		if left, _ := os.ReadDir(f.workspace); len(left) != 0 {
			t.Fatalf("left behind: %v", left)
		}
		wiped(f)
	})
}

func TestRunCanCollectWhatTheAgentWrote(t *testing.T) {
	f := setup(t)
	t.Setenv("FAKE_WRITE", "1")
	sb := f.create(t, CreateOptions{})
	if _, err := sb.Run(context.Background(), nil, 10*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	found, err := sb.Collect([]string{"out/**"})
	if err != nil || len(found) != 1 || filepath.Base(found[0]) != "report.md" {
		t.Fatalf("found = %v, err = %v", found, err)
	}
}

// ── workspace isolation ──────────────────────────────────────────────────

func TestCreateWipesAPreviousAttempt(t *testing.T) {
	f := setup(t)
	if err := os.MkdirAll(filepath.Join(f.workspace, ".agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(f.tmp, "host-file")
	if err := os.WriteFile(outside, []byte("host"), 0o644); err != nil {
		t.Fatal(err)
	}
	// An earlier container left a link aimed at a host file.
	if err := os.Symlink(outside, filepath.Join(f.workspace, ".agent", "env")); err != nil {
		t.Fatal(err)
	}

	sb := f.create(t, CreateOptions{})
	if _, err := sb.StageBytes(".agent/env", []byte("SECRET=1\n")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(outside); string(got) != "host" {
		t.Fatalf("host file overwritten: %q", got)
	}
	if info, _ := os.Lstat(filepath.Join(f.workspace, ".agent", "env")); info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("staged file is still a link")
	}
}

func TestStageRefusesToEscape(t *testing.T) {
	f := setup(t)
	sb := f.create(t, CreateOptions{})
	for _, dest := range []string{"../x", "/etc/passwd", "a/../../x"} {
		var sbErr *Error
		if _, err := sb.StageBytes(dest, []byte("x")); !errors.As(err, &sbErr) {
			t.Errorf("StageBytes(%q) = %v, want a refusal", dest, err)
		}
	}
}

func TestStageDoesNotWriteThroughLinks(t *testing.T) {
	f := setup(t)
	sb := f.create(t, CreateOptions{})
	outsideDir := filepath.Join(f.tmp, "outside")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(f.workspace, "linked")); err != nil {
		t.Fatal(err)
	}
	var sbErr *Error
	if _, err := sb.StageBytes("linked/file", []byte("x")); !errors.As(err, &sbErr) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	// A dangling link out of the workspace is caught too.
	if err := os.Symlink(filepath.Join(f.tmp, "not-yet"), filepath.Join(f.workspace, "dangling")); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.StageBytes("dangling/file", []byte("x")); !errors.As(err, &sbErr) {
		t.Fatalf("dangling link: err = %v, want a refusal", err)
	}
	if entries, _ := os.ReadDir(outsideDir); len(entries) != 0 {
		t.Fatalf("wrote outside: %v", entries)
	}
}

func TestStageCopiesFilesAndDirectories(t *testing.T) {
	f := setup(t)
	sb := f.create(t, CreateOptions{})
	src := filepath.Join(f.tmp, "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Stage(src, "inputs"); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Stage(filepath.Join(src, "sub", "a.txt"), "single/a.txt"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"inputs/sub/a.txt", "single/a.txt"} {
		if info, err := os.Stat(filepath.Join(f.workspace, p)); err != nil || !info.Mode().IsRegular() {
			t.Errorf("%s not staged: %v", p, err)
		}
	}
}

func TestCollectDropsLinksOutOfTheWorkspace(t *testing.T) {
	f := setup(t)
	sb := f.create(t, CreateOptions{})
	secret := filepath.Join(f.tmp, "secret")
	if err := os.WriteFile(secret, []byte("host secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(f.workspace, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "ok.md"), []byte("fine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(out, "leak.md")); err != nil {
		t.Fatal(err)
	}
	// A link that stays inside the workspace is harmless.
	if err := os.Symlink("ok.md", filepath.Join(out, "alias.md")); err != nil {
		t.Fatal(err)
	}

	found, err := sb.Collect([]string{"out/*.md", "../secret", "/etc/*"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range found {
		names = append(names, filepath.Base(p))
	}
	if !reflect.DeepEqual(names, []string{"alias.md", "ok.md"}) {
		t.Fatalf("collected %v", names)
	}
}

func TestResolveInside(t *testing.T) {
	f := setup(t)
	if err := os.MkdirAll(f.workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	realRoot, _ := fsutil.Realpath(f.workspace)
	if got, err := ResolveInside(f.workspace, "a/b"); err != nil || got != filepath.Join(realRoot, "a", "b") {
		t.Fatalf("ResolveInside = %q, %v", got, err)
	}
	var sbErr *Error
	if _, err := ResolveInside(f.workspace, ".."); !errors.As(err, &sbErr) {
		t.Fatalf("'..' must be refused, got %v", err)
	}
}
