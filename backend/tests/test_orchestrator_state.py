"""
Test that a failing node preserves upstream state (no dropped messages/artifacts).
"""
import unittest
from unittest import mock

from src.engine.orchestrator import make_node_func
from src.registry.base_executor import ExecutionContext


class _FailingExecutor:
    async def execute(self, node_config, state, context):
        raise RuntimeError("boom")


class TestNodeStatePreservation(unittest.TestCase):
    def test_failure_preserves_upstream_state(self):
        func = make_node_func(
            {"id": "n1"},
            {"name": "n1", "node_type_key": "cli_agent", "params": {}},
            {"executor_key": "cli_agent"},
            None,
        )
        prior = {
            "messages": [{"role": "user", "content": "hi"}],
            "artifacts": {"upstream_output": "x"},
            "status": "completed",
        }

        with mock.patch(
            "src.engine.orchestrator.get_executor", return_value=_FailingExecutor()
        ):
            result = func(prior)

        self.assertEqual(result["messages"], prior["messages"])
        self.assertEqual(result["artifacts"]["upstream_output"], "x")
        self.assertEqual(result["status"], "failed")
        self.assertEqual(result["error"], "boom")
        self.assertEqual(result["current_step"], "n1")

    def test_failure_is_recorded_on_the_node_and_published(self):
        """An exception must reach the run log and survive later nodes: the
        state's single `error` slot is overwritten by whatever runs next."""
        bus = mock.Mock()
        context = ExecutionContext(thread_id="t1", event_bus=bus)
        func = make_node_func(
            {"id": "triage"},
            {"name": "triage", "node_type_key": "cli_agent", "params": {}},
            {"executor_key": "cli_agent"},
            context,
        )
        with mock.patch(
            "src.engine.orchestrator.get_executor", return_value=_FailingExecutor()
        ):
            result = func({"messages": [], "artifacts": {}})

        artifacts = result["artifacts"]
        self.assertEqual(artifacts["triage_status"], "failed")
        self.assertEqual(artifacts["triage_error"], "boom")
        self.assertIn("RuntimeError: boom", artifacts["triage_traceback"])
        self.assertIsInstance(artifacts["triage_duration_ms"], int)
        self.assertEqual(result["failed_steps"], ["triage"])

        events = [c.args[1] for c in bus.publish_sync.call_args_list]
        self.assertEqual([e["event"] for e in events], ["node_started", "node_failed"])
        self.assertEqual(events[1]["node"], "triage")
        self.assertEqual(events[1]["level"], "error")
        self.assertIn("boom", events[1]["data"])

    def test_executor_reported_failure_is_recorded(self):
        """A node that returns status=failed (non-zero exit) without raising
        is a failure too, not a 'completed step'."""

        class _ExitsNonZero:
            async def execute(self, node_config, state, context):
                return {**state, "status": "failed", "error": "CLI exited with code 1"}

        func = make_node_func(
            {"id": "fix"},
            {"name": "fix", "node_type_key": "cli_agent", "params": {}},
            {"executor_key": "cli_agent"},
            None,
        )
        with mock.patch("src.engine.orchestrator.get_executor", return_value=_ExitsNonZero()):
            result = func({"messages": [], "artifacts": {}})

        self.assertEqual(result["artifacts"]["fix_status"], "failed")
        self.assertEqual(result["artifacts"]["fix_error"], "CLI exited with code 1")
        self.assertEqual(result["failed_steps"], ["fix"])
        self.assertEqual(result["completed_steps"], ["fix"])


if __name__ == "__main__":
    unittest.main()
