"""
Sandbox abstraction for running untrusted agent commands.

A sandbox owns one host directory, its workspace, which is the only part of
the host the sandboxed process can see. The lifecycle is:

    create -> stage inputs -> run (streaming output, with a timeout)
           -> collect artifacts -> destroy

The workspace is written by the untrusted process, so every host-side read or
write into it goes through `resolve_inside`. A symlink the process planted
(say `report.md -> /etc/shadow`) must never make the host read or overwrite a
file outside the workspace.
"""
import glob as globlib
import os
import shutil
from abc import ABC, abstractmethod
from dataclasses import dataclass
from typing import Awaitable, Callable, Dict, List, Optional

OutputCallback = Callable[[str], Awaitable[None]]


class SandboxError(RuntimeError):
    pass


@dataclass
class SandboxResult:
    exit_code: int
    output: str


def resolve_inside(root: str, relative: str) -> str:
    """Join `relative` onto `root`, refusing any result that resolves outside it.

    Symlinks are resolved first, so a link pointing out of the workspace is
    caught even when the path itself looks harmless.
    """
    if os.path.isabs(relative):
        raise SandboxError(f"Path must be relative to the workspace: {relative!r}")
    real_root = os.path.realpath(root)
    target = os.path.realpath(os.path.join(real_root, relative))
    if target != real_root and not target.startswith(real_root + os.sep):
        raise SandboxError(f"Path escapes the workspace: {relative!r}")
    return target


def collect_files(workspace: str, patterns: List[str]) -> List[str]:
    """Host paths of workspace files matching the globs, in a stable order.

    Matches that resolve outside the workspace are dropped. Call this only
    after the sandboxed process has stopped, so nothing can swap a file for a
    link between the check and the read.
    """
    real_root = os.path.realpath(workspace)
    found: List[str] = []
    for pattern in patterns:
        if os.path.isabs(pattern) or ".." in pattern.replace("\\", "/").split("/"):
            continue
        for path in sorted(globlib.glob(os.path.join(workspace, pattern), recursive=True)):
            real = os.path.realpath(path)
            if not real.startswith(real_root + os.sep):
                continue
            if os.path.isfile(real) and path not in found:
                found.append(path)
    return found


class BaseSandbox(ABC):
    def __init__(self, workspace: str):
        self.workspace = workspace

    def stage(self, source: str, dest: str) -> str:
        """Copy a host file or directory into the workspace at `dest`; returns the host path."""
        target = resolve_inside(self.workspace, dest)
        os.makedirs(os.path.dirname(target), exist_ok=True)
        if os.path.isdir(source):
            shutil.copytree(source, target, symlinks=True, dirs_exist_ok=True)
        else:
            self._clear(target)
            shutil.copy2(source, target)
        return target

    def stage_bytes(self, dest: str, content: bytes) -> str:
        """Write `content` to `dest` inside the workspace; returns the host path."""
        target = resolve_inside(self.workspace, dest)
        os.makedirs(os.path.dirname(target), exist_ok=True)
        self._clear(target)
        with open(target, "wb") as f:
            f.write(content)
        return target

    def collect(self, patterns: List[str]) -> List[str]:
        """Host paths of workspace files matching the globs; see collect_files."""
        return collect_files(self.workspace, patterns)

    @staticmethod
    def _clear(target: str) -> None:
        # Replace rather than write through: an existing entry may be a link.
        if os.path.islink(target) or os.path.isfile(target):
            os.remove(target)

    @abstractmethod
    async def run(
        self,
        command: List[str],
        timeout: Optional[float],
        on_output: Optional[OutputCallback] = None,
    ) -> SandboxResult:
        """Run `command` in the sandbox, streaming each output line to `on_output`.

        Raises TimeoutError after `timeout` seconds, having stopped the process.
        """

    @abstractmethod
    async def destroy(self) -> None:
        """Stop and remove the sandbox. Safe to call more than once."""


class BaseSandboxProvider(ABC):
    @abstractmethod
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
        labels: Optional[Dict[str, str]] = None,
    ) -> BaseSandbox:
        """Prepare a sandbox around `workspace`, a host directory it fully owns.

        `env_file` must live outside `workspace`: the sandboxed process can
        read everything inside it. `network` names the network the sandbox
        joins (None = no network at all). `oci_runtime` selects the container
        runtime, e.g. "runsc" for gVisor. `labels` tag the sandbox so a
        restarted runner can find and remove the ones it left behind.
        """
