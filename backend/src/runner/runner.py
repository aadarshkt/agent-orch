"""
The data-plane process. One per host; runs up to `capacity` sandboxes at once.

    loop:
      heartbeat (runners row)
      reap_expired()
      claim(capacity - running)          -> start run_trial() tasks
      renew(held)                        -> stop sandboxes for lost leases

    run_trial:
      issue gateway key -> stage workspace (repo, task files) -> sandbox.run()
      (stream logs to the TraceSink) -> grade -> upload out/ artifacts
      -> classify -> complete() -> revoke key -> destroy sandbox

Everything is asyncio in one process: 50-200 concurrent sandboxes per host is
I/O waiting, not CPU. Blocking calls (git, DB) go through asyncio.to_thread.

Milestones 3 and 4 in docs/BUILD_GUIDE.md.
"""
import socket
from dataclasses import dataclass, field
from typing import Dict

from src.db.models import Trial
from src.sandbox.base import BaseSandboxProvider
from src.telemetry.sink import TraceSink


@dataclass
class RunnerConfig:
    runner_id: str = field(default_factory=lambda: f"{socket.gethostname()}-runner")
    capacity: int = 20
    poll_seconds: float = 1.0
    heartbeat_seconds: float = 10.0
    workspace_root: str = "/tmp/agent-orch/trials"
    gateway_url: str = "http://gateway:8020"


class Runner:
    def __init__(self, config: RunnerConfig, provider: BaseSandboxProvider, sink: TraceSink):
        self.config = config
        self.provider = provider
        self.sink = sink
        self.running: Dict[str, object] = {}   # trial id -> asyncio.Task

    async def run_forever(self) -> None:
        """The loop above. Stops claiming on SIGTERM, lets running trials
        finish (or until a drain timeout), then exits."""
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 4")

    async def run_trial(self, trial: Trial) -> None:
        """One trial end to end. Must ALWAYS reach complete() and destroy the
        sandbox, whatever raises in between (try/finally is the whole job)."""
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 3")

    async def reap_orphans(self) -> None:
        """On startup: remove containers labelled with this runner's id that no
        held lease accounts for (left by a crash). Needs sandbox labels."""
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 4")
