"""Deciding whose fault a failed trial was. Milestone 3."""
from typing import Optional

from src.runner.lease import Outcome

# `docker run` itself failed (bad image, daemon error), before the agent ran.
DOCKER_RUN_FAILED = 125
DOCKER_CMD_NOT_EXECUTABLE = 126
DOCKER_CMD_NOT_FOUND = 127


def classify(
    exit_code: Optional[int],
    timed_out: bool = False,
    budget_exceeded: bool = False,
    oom_killed: bool = False,
    sandbox_error: Optional[str] = None,
) -> Outcome:
    """Map what happened to an Outcome with the right failure_kind.

    Getting this wrong corrupts every benchmark: an image-pull failure scored
    as "model failed" makes a model look worse than it is. Rules:
    - sandbox_error (we failed before/around the agent) -> infra
    - budget_exceeded -> budget, timed_out -> timeout (budget wins if both)
    - exit 125 -> infra; 126/127 -> infra too (the image's entrypoint is broken,
      which is the harness author's bug, not the model's)
    - oom_killed -> agent (the agent's process used the memory), with an error
      message that says so
    - 0 -> succeeded; any other code -> agent
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 3")
