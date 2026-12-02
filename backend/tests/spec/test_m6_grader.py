"""Milestone 6: the command grader."""
import pytest

from src.config.schema import GraderSpec, TaskSpec
from src.graders.base import GradeContext, build_grader
from src.sandbox.base import SandboxResult

pytestmark = pytest.mark.xfail(raises=NotImplementedError, reason="milestone 6: src/graders/command.py")


class FakeSandbox:
    def __init__(self, exit_code=0, output="ok", timeout=False):
        self.exit_code, self.output, self.timeout = exit_code, output, timeout
        self.commands = []

    async def run(self, command, timeout, on_output=None):
        self.commands.append((command, timeout))
        if self.timeout:
            raise TimeoutError("too slow")
        return SandboxResult(exit_code=self.exit_code, output=self.output)


def ctx(sandbox, check=("pytest", "-q")):
    return GradeContext(task=TaskSpec(id="t", prompt="p", check=list(check)), sandbox=sandbox, workspace="/tmp/ws")


def grader(**overrides):
    return build_grader(GraderSpec(**{"type": "command", "name": "tests", **overrides}))


async def test_pass_and_fail():
    ok = await grader().grade(ctx(FakeSandbox(0)))
    assert (ok.grader, ok.passed, ok.score, ok.details["exit_code"]) == ("tests", True, 1.0, 0)
    bad = await grader().grade(ctx(FakeSandbox(1)))
    assert (bad.passed, bad.score) == (False, 0.0)


async def test_task_check_and_override():
    sandbox = FakeSandbox()
    await grader(timeout="2m").grade(ctx(sandbox))
    assert sandbox.commands == [(["pytest", "-q"], 120)]
    sandbox = FakeSandbox()
    await grader(command=["make", "test"]).grade(ctx(sandbox))
    assert sandbox.commands[0][0] == ["make", "test"]


async def test_no_command_is_ungradable_not_failed():
    result = await grader().grade(ctx(FakeSandbox(), check=()))
    assert result.passed is None and result.details.get("reason")


async def test_timeout_fails_with_flag():
    result = await grader().grade(ctx(FakeSandbox(timeout=True)))
    assert result.passed is False and result.details["timed_out"] is True


async def test_output_is_tail_only():
    result = await grader().grade(ctx(FakeSandbox(1, "x" * 100_000 + "AssertionError: boom")))
    out = result.details["output"]
    assert len(out.encode()) <= 4096 and out.endswith("AssertionError: boom")
