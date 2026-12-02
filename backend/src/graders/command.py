"""The command grader: pass iff a check command exits 0. Milestone 6."""
from src.config.schema import GraderSpec
from src.graders.base import GradeContext, GradeResult


class CommandGrader:
    def __init__(self, spec: GraderSpec):
        self.spec = spec
        self.name = spec.name

    async def grade(self, ctx: GradeContext) -> GradeResult:
        """Run spec.command (or the task's `check` when that's empty) in the
        trial sandbox with spec.timeout.

        - exit 0 -> passed=True, score=1.0; non-zero -> passed=False, score=0.0
        - details: exit_code, duration_ms, and the LAST 4 KB of output (the
          failing assertion is at the end, and a 50 MB test log must not land
          in a JSON column)
        - no command at all -> passed=None with details.reason, not False:
          "ungradable" and "failed" are different facts
        - timeout -> passed=False, details.timed_out=True
        - the agent may have tampered with the tests; note in a comment how
          you'd defend against that (hint: stage the check files after the
          agent exits, from the original task source)
        """
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 6")
