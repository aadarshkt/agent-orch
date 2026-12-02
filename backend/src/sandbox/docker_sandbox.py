"""
Hardened Docker sandbox.

Each run is a fresh `docker run` with:

    --cap-drop=ALL                      no Linux capabilities, even as root
    --security-opt=no-new-privileges    setuid binaries can't raise privileges
    --pids-limit=256                    a fork bomb hits a wall, not the host
    --memory / --memory-swap / --cpus   bounded resources, swap included
    -v <workspace>:/workspace           the only host path it can see
    --platform (optional)               pin the image architecture

The host's Docker socket is never mounted: a process that can reach the daemon
can start a privileged container and own the host. The orchestrator itself
does talk to the daemon (resolved by the docker CLI from DOCKER_HOST or the
active context), but nothing it hands the sandbox leads back to it.

The platform comes from the runtime's `platform` field, else SANDBOX_PLATFORM,
else DOCKER_DEFAULT_PLATFORM. On Apple Silicon, `linux/amd64` lets Docker run
an amd64-only image under Rosetta/QEMU instead of failing with "no matching
manifest for linux/arm64/v8" (exit 125).

Containers are named, so a timed-out run is removed with `docker rm -f`.
Killing the docker client alone would leave the container running unbounded.
"""
import asyncio
import os
import shutil
import uuid
from typing import Dict, List, Optional

from src.sandbox.base import (
    BaseSandbox,
    BaseSandboxProvider,
    OutputCallback,
    SandboxError,
    SandboxResult,
)

DEFAULT_PIDS_LIMIT = 256
DEFAULT_MEMORY = os.getenv("SANDBOX_DEFAULT_MEMORY", "4g")
DEFAULT_CPUS = os.getenv("SANDBOX_DEFAULT_CPUS", "2")
CONTAINER_WORKSPACE = "/workspace"


def default_platform() -> Optional[str]:
    """The platform to pin when the runtime doesn't name one (None: let Docker pick)."""
    return os.getenv("SANDBOX_PLATFORM") or os.getenv("DOCKER_DEFAULT_PLATFORM") or None

HARDENING_FLAGS = [
    "--cap-drop=ALL",
    "--security-opt=no-new-privileges",
]


def docker_socket_paths() -> List[str]:
    """Every place a Docker daemon socket might live on this host."""
    paths = [
        "/var/run/docker.sock",
        "/run/docker.sock",
        os.path.expanduser("~/.docker/run/docker.sock"),  # Docker Desktop
    ]
    docker_host = os.getenv("DOCKER_HOST", "")
    if docker_host.startswith("unix://"):
        paths.append(docker_host[len("unix://"):])
    return paths


def check_mount_source(path: str) -> None:
    """Refuse to mount the filesystem root, a Docker socket, or a directory holding one."""
    real = os.path.realpath(path)
    if real == os.sep:
        raise SandboxError("Refusing to mount the host root filesystem into a sandbox.")
    for socket_path in docker_socket_paths():
        # The socket is often itself a link (Docker Desktop points
        # /var/run/docker.sock into ~/.docker), so mounting the directory of
        # the link or of its target both expose it.
        candidates = {
            os.path.realpath(socket_path),
            os.path.join(os.path.realpath(os.path.dirname(socket_path)), os.path.basename(socket_path)),
        }
        for sock in candidates:
            if real == sock or sock.startswith(real.rstrip(os.sep) + os.sep):
                raise SandboxError(
                    f"Refusing to mount {path}: it exposes the Docker socket {socket_path}."
                )


class DockerSandbox(BaseSandbox):
    def __init__(
        self,
        workspace: str,
        image: str,
        name: str,
        env_file: Optional[str],
        cpus: str,
        memory: str,
        pids_limit: int,
        docker_bin: str = "docker",
        platform: Optional[str] = None,
        network: Optional[str] = None,
        oci_runtime: Optional[str] = None,
        labels: Optional[Dict[str, str]] = None,
    ):
        super().__init__(workspace)
        self.image = image
        self.name = name
        self.env_file = env_file
        self.cpus = cpus
        self.memory = memory
        self.pids_limit = pids_limit
        self.docker_bin = docker_bin
        self.platform = platform
        # TODO(you): BUILD_GUIDE milestone 3. Accepted but not yet applied in
        # run_args(): today every sandbox gets Docker's default bridge network
        # (full internet) and runc.
        self.network = network
        self.oci_runtime = oci_runtime
        self.labels = dict(labels or {})

    def run_args(self, command: List[str]) -> List[str]:
        """The full `docker run` invocation for `command`."""
        check_mount_source(self.workspace)
        args = [self.docker_bin, "run", "--rm", "--name", self.name]
        if self.platform:
            args += ["--platform", self.platform]
        args += HARDENING_FLAGS
        args += [f"--pids-limit={self.pids_limit}"]
        args += ["--cpus", str(self.cpus)]
        # Swap equal to memory means no swap on top: the limit is the limit.
        args += ["--memory", str(self.memory), "--memory-swap", str(self.memory)]
        if self.env_file:
            # Secrets go through an env-file, never -e (which leaks to the
            # process table and `docker inspect`). The docker client reads it
            # on the host, so this is a host path.
            args += ["--env-file", self.env_file]
        args += ["-v", f"{self.workspace}:{CONTAINER_WORKSPACE}", "-w", CONTAINER_WORKSPACE]
        if command:
            args += ["--entrypoint", ""]
        args.append(self.image)
        args += [str(c) for c in command]
        return args

    async def run(
        self,
        command: List[str],
        timeout: Optional[float],
        on_output: Optional[OutputCallback] = None,
    ) -> SandboxResult:
        proc = await asyncio.create_subprocess_exec(
            *self.run_args(command),
            stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.STDOUT,
        )
        lines: List[str] = []

        async def pump():
            while True:
                line = await proc.stdout.readline()
                if not line:
                    break
                text = line.decode(errors="replace").rstrip("\n")
                lines.append(text)
                if text and on_output:
                    await on_output(text)

        pump_task = asyncio.create_task(pump())
        try:
            exit_code = await asyncio.wait_for(proc.wait(), timeout=timeout)
            await pump_task
        except asyncio.TimeoutError:
            proc.kill()
            await proc.wait()
            await self.destroy()
            # A leftover child can hold the pipe open; output after a kill is moot.
            pump_task.cancel()
            await asyncio.gather(pump_task, return_exceptions=True)
            raise TimeoutError(f"Sandbox timed out after {timeout}s")

        return SandboxResult(exit_code=exit_code, output="\n".join(lines))

    async def destroy(self) -> None:
        # With --rm a finished container is already gone; this is for the rest.
        proc = await asyncio.create_subprocess_exec(
            self.docker_bin, "rm", "-f", self.name,
            stdout=asyncio.subprocess.DEVNULL,
            stderr=asyncio.subprocess.DEVNULL,
        )
        await proc.wait()


class DockerSandboxProvider(BaseSandboxProvider):
    def __init__(self, docker_bin: str = "docker"):
        self.docker_bin = docker_bin

    def create(
        self,
        workspace: str,
        image: str,
        env_file: Optional[str] = None,
        resource_limits: Optional[Dict] = None,
        name_hint: str = "",
        platform: Optional[str] = None,
        network: Optional[str] = None,
        oci_runtime: Optional[str] = None,
        labels: Optional[Dict] = None,
    ) -> DockerSandbox:
        """Prepare a sandbox around an empty `workspace`.

        Anything already in the directory was written by an earlier sandboxed
        run, and may include links planted to redirect the host's own writes,
        so the directory is wiped and recreated.
        """
        check_mount_source(workspace)
        if os.path.lexists(workspace):
            if os.path.islink(workspace) or not os.path.isdir(workspace):
                os.remove(workspace)
            else:
                shutil.rmtree(workspace)
        os.makedirs(workspace)

        limits = resource_limits or {}
        return DockerSandbox(
            workspace=workspace,
            image=image,
            name=_container_name(name_hint),
            env_file=env_file,
            cpus=str(limits.get("cpus") or DEFAULT_CPUS),
            memory=str(limits.get("memory") or DEFAULT_MEMORY),
            pids_limit=int(limits.get("pids") or DEFAULT_PIDS_LIMIT),
            docker_bin=self.docker_bin,
            platform=platform or default_platform(),
            network=network,
            oci_runtime=oci_runtime,
            labels=labels,
        )


def _container_name(hint: str) -> str:
    # Docker names allow [a-zA-Z0-9_.-]; keep the hint readable in `docker ps`.
    safe = "".join(c if c.isalnum() or c in "_.-" else "-" for c in hint)[:40].strip("-.")
    suffix = uuid.uuid4().hex[:12]
    return f"agent-orch-{safe}-{suffix}" if safe else f"agent-orch-{suffix}"
