"""
Graders decide whether a trial succeeded. The agent's exit code never does.

A grader runs after the agent exits, against the same workspace. The command
grader re-enters the sandbox to run the task's `check`. More kinds (LLM judge,
PoC reproduction for security findings) plug in through the same interface.
"""
from dataclasses import dataclass, field
from typing import Any, Dict, Optional, Protocol

from src.config.schema import GraderSpec, TaskSpec
from src.sandbox.base import BaseSandbox


@dataclass(frozen=True)
class GradeResult:
    grader: str
    passed: Optional[bool]          # None = could not grade (an infra problem)
    score: Optional[float] = None   # 0..1
    details: Dict[str, Any] = field(default_factory=dict)


@dataclass
class GradeContext:
    task: TaskSpec
    sandbox: BaseSandbox
    workspace: str                  # host path of the trial workspace


class Grader(Protocol):
    name: str

    async def grade(self, ctx: GradeContext) -> GradeResult: ...


def build_grader(spec: GraderSpec) -> Grader:
    from src.graders.command import CommandGrader

    kinds = {"command": CommandGrader}
    return kinds[spec.type](spec)
