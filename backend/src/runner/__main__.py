"""Run with: PYTHONPATH=. python -m src.runner"""
import asyncio
import os
import sys

from src.runner.runner import Runner, RunnerConfig
from src.sandbox.docker_sandbox import DockerSandboxProvider
from src.telemetry.sink import PostgresBatchSink


def main() -> None:
    config = RunnerConfig(
        capacity=int(os.getenv("RUNNER_CAPACITY", "20")),
        workspace_root=os.getenv("WORKSPACE_ROOT", "/tmp/agent-orch/trials"),
        gateway_url=os.getenv("GATEWAY_URL", "http://localhost:8020"),
    )
    runner = Runner(config, DockerSandboxProvider(), PostgresBatchSink())
    try:
        asyncio.run(runner.run_forever())
    except NotImplementedError as e:
        print(f"[runner] not built yet: {e}", file=sys.stderr)


if __name__ == "__main__":
    main()
