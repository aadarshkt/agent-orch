package sandbox

// Hardened Docker sandbox.
//
// Each run is a fresh `docker run` with:
//
//	--cap-drop=ALL                      no Linux capabilities, even as root
//	--security-opt=no-new-privileges    setuid binaries can't raise privileges
//	                                    (off with SANDBOX_NO_NEW_PRIVILEGES=false)
//	--pids-limit=256                    a fork bomb hits a wall, not the host
//	--memory / --memory-swap / --cpus   bounded resources, swap included
//	-v <workspace>:/workspace           the only host path it can see
//	--platform (optional)               pin the image architecture
//
// The host's Docker socket is never mounted: a process that can reach the
// daemon can start a privileged container and own the host. The runner
// itself does talk to the daemon (the docker CLI finds it from DOCKER_HOST
// or the active context), but nothing it hands the sandbox leads back to it.
//
// The platform comes from the runtime's `platform` field, else
// SANDBOX_PLATFORM, else DOCKER_DEFAULT_PLATFORM. On Apple Silicon,
// `linux/amd64` lets Docker run an amd64-only image under Rosetta/QEMU
// instead of failing with "no matching manifest for linux/arm64/v8" (exit
// 125).
//
// Containers are named, so a timed-out run is removed with `docker rm -f`.
// Killing the docker client alone would leave the container running
// unbounded.

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aadarshkt/agent-orch/backend/internal/fsutil"
)

const (
	DefaultPidsLimit   = 256
	ContainerWorkspace = "/workspace"
	// wipeTimeout bounds deleting an earlier attempt's workspace.
	wipeTimeout = 2 * time.Minute
)

// HardeningFlags go on every `docker run`.
//
// SANDBOX_NO_NEW_PRIVILEGES=false drops no-new-privileges, for hosts running
// snap-packaged Docker, where no container can start with it. Any other
// value keeps it. See "Known security gaps" in the README.
func HardeningFlags() []string {
	flags := []string{"--cap-drop=ALL"}
	if os.Getenv("SANDBOX_NO_NEW_PRIVILEGES") != "false" {
		flags = append(flags, "--security-opt=no-new-privileges")
	}
	return flags
}

func defaultMemory() string { return envOr("SANDBOX_DEFAULT_MEMORY", "4g") }
func defaultCPUs() string   { return envOr("SANDBOX_DEFAULT_CPUS", "2") }

// DefaultPlatform is the platform to pin when the runtime doesn't name one
// ("" lets Docker pick).
func DefaultPlatform() string {
	return envOr("SANDBOX_PLATFORM", os.Getenv("DOCKER_DEFAULT_PLATFORM"))
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// DockerSocketPaths lists every place a Docker daemon socket might live on
// this host.
func DockerSocketPaths() []string {
	paths := []string{"/var/run/docker.sock", "/run/docker.sock"}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(home, ".docker", "run", "docker.sock")) // Docker Desktop
	}
	if host := os.Getenv("DOCKER_HOST"); strings.HasPrefix(host, "unix://") {
		paths = append(paths, strings.TrimPrefix(host, "unix://"))
	}
	return paths
}

// CheckMountSource refuses to mount the filesystem root, a Docker socket, or
// a directory holding one.
func CheckMountSource(path string) error {
	real, err := fsutil.Realpath(path)
	if err != nil {
		return err
	}
	if real == "/" {
		return errorf("refusing to mount the host root filesystem into a sandbox")
	}
	for _, socket := range DockerSocketPaths() {
		// The socket is often itself a link (Docker Desktop points
		// /var/run/docker.sock into ~/.docker), so mounting the directory of
		// the link or of its target both expose it.
		var candidates []string
		if resolved, err := fsutil.Realpath(socket); err == nil {
			candidates = append(candidates, resolved)
		}
		if dir, err := fsutil.Realpath(filepath.Dir(socket)); err == nil {
			candidates = append(candidates, filepath.Join(dir, filepath.Base(socket)))
		}
		for _, sock := range candidates {
			if fsutil.IsInside(real, sock) {
				return errorf("refusing to mount %s: it exposes the Docker socket %s", path, socket)
			}
		}
	}
	return nil
}

type DockerSandbox struct {
	Workspace
	Image     string
	Name      string
	EnvFile   string
	CPUs      string
	Memory    string
	PidsLimit int
	DockerBin string
	Platform  string
	// Network is the Docker network to join; "" means none at all.
	Network    string
	OCIRuntime string
	Labels     map[string]string
}

// RunArgs is the full `docker run` invocation for command.
func (s *DockerSandbox) RunArgs(command []string) ([]string, error) {
	if err := CheckMountSource(s.Root); err != nil {
		return nil, err
	}
	args := []string{s.DockerBin, "run", "--rm", "--name", s.Name}
	if s.Platform != "" {
		args = append(args, "--platform", s.Platform)
	}
	args = append(args, HardeningFlags()...)
	args = append(args, fmt.Sprintf("--pids-limit=%d", s.PidsLimit))
	args = append(args, "--cpus", s.CPUs)
	// Swap equal to memory means no swap on top: the limit is the limit.
	args = append(args, "--memory", s.Memory, "--memory-swap", s.Memory)
	if s.EnvFile != "" {
		// Secrets go through an env-file, never -e (which leaks to the
		// process table and `docker inspect`). The docker client reads it on
		// the host, so this is a host path.
		args = append(args, "--env-file", s.EnvFile)
	}
	network := s.Network
	if network == "" {
		// Docker's default is the bridge network, with full internet
		// access; a sandbox gets a network only when asked.
		network = "none"
	}
	args = append(args, "--network", network)
	if s.OCIRuntime != "" {
		args = append(args, "--runtime", s.OCIRuntime)
	}
	labelKeys := make([]string, 0, len(s.Labels))
	for k := range s.Labels {
		labelKeys = append(labelKeys, k)
	}
	sort.Strings(labelKeys)
	for _, k := range labelKeys {
		args = append(args, "--label", k+"="+s.Labels[k])
	}
	args = append(args, "-v", s.Root+":"+ContainerWorkspace, "-w", ContainerWorkspace)
	if len(command) > 0 {
		args = append(args, "--entrypoint", "")
	}
	args = append(args, s.Image)
	return append(args, command...), nil
}

func (s *DockerSandbox) Run(ctx context.Context, command []string, timeout time.Duration, onOutput func(string)) (Result, error) {
	args, err := s.RunArgs(command)
	if err != nil {
		return Result{}, err
	}
	// stdout and stderr share one pipe, so lines arrive in the order the
	// process wrote them.
	reader, writer, err := os.Pipe()
	if err != nil {
		return Result{}, err
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdout, cmd.Stderr = writer, writer
	if err := cmd.Start(); err != nil {
		reader.Close()
		writer.Close()
		return Result{}, err
	}
	writer.Close() // the child holds its own copy

	var lines []string
	pumped := make(chan struct{})
	go func() {
		defer close(pumped)
		buf := bufio.NewReader(reader)
		for {
			line, err := buf.ReadString('\n')
			if line != "" || err == nil {
				text := strings.ToValidUTF8(strings.TrimSuffix(line, "\n"), "�")
				lines = append(lines, text)
				if text != "" && onOutput != nil {
					onOutput(text)
				}
			}
			if err != nil {
				return
			}
		}
	}()

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	var deadline <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		deadline = timer.C
	}

	select {
	case waitErr := <-exited:
		<-pumped
		reader.Close()
		code := 0
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		} else if waitErr != nil {
			return Result{}, waitErr
		}
		return Result{ExitCode: code, Output: strings.Join(lines, "\n")}, nil

	case <-deadline:
		s.stop(cmd, exited, reader, pumped)
		return Result{}, fmt.Errorf("%w after %s", ErrTimeout, timeout)

	case <-ctx.Done():
		s.stop(cmd, exited, reader, pumped)
		return Result{}, ctx.Err()
	}
}

// stop kills the docker client, removes the container (killing the client
// alone would leave it running), and abandons the output: a leftover child
// can hold the pipe open, and output after a kill is moot.
func (s *DockerSandbox) stop(cmd *exec.Cmd, exited <-chan error, reader io.Closer, pumped <-chan struct{}) {
	_ = cmd.Process.Kill()
	<-exited
	_ = s.Destroy(context.Background())
	reader.Close()
	<-pumped
}

// Destroy removes the container. With --rm a finished container is already
// gone; this is for the rest.
func (s *DockerSandbox) Destroy(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, s.DockerBin, "rm", "-f", s.Name)
	_ = cmd.Run() // "no such container" is the usual answer, and fine
	return nil
}

// Purge deletes the workspace.
func (s *DockerSandbox) Purge(ctx context.Context) error {
	return s.wipe(ctx)
}

// wipe removes the workspace directory. Agents usually run as root in their
// container, so on Linux the directories they create belong to root and the
// runner's user can't empty them; a throwaway container of the same image
// does that instead. It has no network, sees only the workspace, and runs a
// fixed command (rm doesn't follow links).
func (s *DockerSandbox) wipe(ctx context.Context) error {
	err := os.RemoveAll(s.Root)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if err := CheckMountSource(s.Root); err != nil {
		return err
	}
	args := []string{"run", "--rm", "--name", containerName("wipe")}
	if s.Platform != "" {
		args = append(args, "--platform", s.Platform)
	}
	args = append(args, HardeningFlags()...)
	args = append(args, "--cap-add=DAC_OVERRIDE", "--cap-add=FOWNER", "--user", "0:0",
		"--pids-limit=64", "--memory", "256m", "--network", "none")
	if s.OCIRuntime != "" {
		args = append(args, "--runtime", s.OCIRuntime)
	}
	args = append(args, "-v", s.Root+":"+ContainerWorkspace, "--entrypoint", "", s.Image,
		"sh", "-c", "rm -rf "+ContainerWorkspace+"/* "+ContainerWorkspace+"/.[!.]* "+ContainerWorkspace+"/..?*")
	if out, runErr := exec.CommandContext(ctx, s.DockerBin, args...).CombinedOutput(); runErr != nil {
		return fmt.Errorf("%w (wiping it in a container: %v: %s)", err, runErr, strings.TrimSpace(string(out)))
	}
	return os.RemoveAll(s.Root)
}

type DockerProvider struct {
	DockerBin string
}

func NewDockerProvider() *DockerProvider { return &DockerProvider{DockerBin: "docker"} }

// Create prepares a sandbox around an empty workspace.
//
// Anything already in the directory was written by an earlier sandboxed run,
// and may include links planted to redirect the host's own writes, so the
// directory is wiped and recreated.
func (p *DockerProvider) Create(opts CreateOptions) (Sandbox, error) {
	if err := CheckMountSource(opts.Workspace); err != nil {
		return nil, err
	}
	// The env file holds the trial's gateway key and any runtime secrets.
	// The agent can read (and upload) everything in its workspace, so the
	// file must live outside it. Checked before the wipe, and again on the
	// resolved paths after it.
	if err := checkEnvFileOutside(opts.Workspace, opts.EnvFile); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(opts.Workspace); err == nil {
		if info.IsDir() {
			ctx, cancel := context.WithTimeout(context.Background(), wipeTimeout)
			defer cancel()
			old := &DockerSandbox{Workspace: Workspace{Root: opts.Workspace}, Image: opts.Image,
				DockerBin: p.DockerBin, Platform: opts.Platform, OCIRuntime: opts.OCIRuntime}
			if old.Platform == "" {
				old.Platform = DefaultPlatform()
			}
			err = old.wipe(ctx)
		} else {
			err = os.Remove(opts.Workspace)
		}
		if err != nil {
			return nil, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(opts.Workspace, 0o755); err != nil {
		return nil, err
	}
	if err := checkEnvFileOutside(opts.Workspace, opts.EnvFile); err != nil {
		return nil, err
	}

	limits := opts.Limits
	if limits.CPUs == "" {
		limits.CPUs = defaultCPUs()
	}
	if limits.Memory == "" {
		limits.Memory = defaultMemory()
	}
	if limits.Pids == 0 {
		limits.Pids = DefaultPidsLimit
	}
	platform := opts.Platform
	if platform == "" {
		platform = DefaultPlatform()
	}
	labels := map[string]string{}
	for k, v := range opts.Labels {
		labels[k] = v
	}
	return &DockerSandbox{
		Workspace:  Workspace{Root: opts.Workspace},
		Image:      opts.Image,
		Name:       containerName(opts.NameHint),
		EnvFile:    opts.EnvFile,
		CPUs:       limits.CPUs,
		Memory:     limits.Memory,
		PidsLimit:  limits.Pids,
		DockerBin:  p.DockerBin,
		Platform:   platform,
		Network:    opts.Network,
		OCIRuntime: opts.OCIRuntime,
		Labels:     labels,
	}, nil
}

// ListLabelled lists containers carrying every one of labels.
func (p *DockerProvider) ListLabelled(ctx context.Context, labels map[string]string) ([]Labelled, error) {
	args := []string{"ps", "-a", "--no-trunc", "--format", "{{.Names}}\t{{.Labels}}"}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--filter", "label="+k+"="+labels[k])
	}
	out, err := exec.CommandContext(ctx, p.DockerBin, args...).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("docker ps: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, err
	}
	var found []Labelled
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		name, rawLabels, ok := strings.Cut(line, "\t")
		if !ok || name == "" {
			continue
		}
		l := Labelled{Name: name, Labels: map[string]string{}}
		for _, pair := range strings.Split(rawLabels, ",") {
			if k, v, ok := strings.Cut(pair, "="); ok {
				l.Labels[k] = v
			}
		}
		found = append(found, l)
	}
	return found, nil
}

// Remove force-removes a container by name.
func (p *DockerProvider) Remove(ctx context.Context, name string) error {
	out, err := exec.CommandContext(ctx, p.DockerBin, "rm", "-f", name).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No such container") {
		return fmt.Errorf("docker rm %s: %s", name, strings.TrimSpace(string(out)))
	}
	return nil
}

// checkEnvFileOutside refuses an env file inside the workspace, comparing
// both the lexical paths and, where they exist, the resolved ones (a link
// in either path must not hide that one is inside the other).
func checkEnvFileOutside(workspace, envFile string) error {
	if envFile == "" {
		return nil
	}
	ws, err := filepath.Abs(workspace)
	if err != nil {
		return err
	}
	env, err := filepath.Abs(envFile)
	if err != nil {
		return err
	}
	inside := fsutil.IsInside(filepath.Clean(ws), filepath.Clean(env))
	if realWS, err := fsutil.Realpath(ws); err == nil {
		if realDir, err := fsutil.Realpath(filepath.Dir(env)); err == nil {
			inside = inside || fsutil.IsInside(realWS, filepath.Join(realDir, filepath.Base(env)))
		}
	}
	if inside {
		return errorf("refusing env file %s: it is inside the workspace %s, where the agent can read it", envFile, workspace)
	}
	return nil
}

// containerName keeps the hint readable in `docker ps`; Docker names allow
// [a-zA-Z0-9_.-].
func containerName(hint string) string {
	safe := []byte(hint)
	for i, c := range safe {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			safe[i] = '-'
		}
	}
	if len(safe) > 40 {
		safe = safe[:40]
	}
	trimmed := strings.Trim(string(safe), "-.")
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	if trimmed == "" {
		return "agent-orch-" + hex.EncodeToString(suffix)
	}
	return "agent-orch-" + trimmed + "-" + hex.EncodeToString(suffix)
}
