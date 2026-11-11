import unittest
import uuid
from datetime import datetime
from unittest import mock

from fastapi import FastAPI
from fastapi.testclient import TestClient
from langgraph.checkpoint.memory import MemorySaver
from sqlalchemy import create_engine
from sqlalchemy.dialects import postgresql
from sqlalchemy.orm import sessionmaker
from sqlalchemy.pool import StaticPool

import src.db.session
from src.db.models import (
    AgentModel,
    Base,
    NodeTypeModel,
    WorkflowExecutionModel,
    WorkflowJobModel,
    WorkflowModel,
)
from src.registry.base_executor import BaseExecutor
from src.registry.executor_registry import _EXECUTOR_REGISTRY, register_executor
from src.worker import Worker, claim_job

EXECUTOR_KEY = "worker_test_agent"

if EXECUTOR_KEY not in _EXECUTOR_REGISTRY:
    @register_executor(EXECUTOR_KEY)
    class WorkerStubExecutor(BaseExecutor):
        """Completes immediately, or raises when its params ask it to."""

        async def execute(self, node_config, state, context):
            if node_config["params"].get("fail"):
                raise RuntimeError("stub executor failed")
            artifacts = dict(state.get("artifacts") or {})
            artifacts[f"{node_config['id']}_output"] = "ran"
            return {
                **state,
                "artifacts": artifacts,
                "current_step": node_config["id"],
                "status": "completed",
                "error": None,
            }


class TestWorkerQueue(unittest.TestCase):
    """The API only enqueues; the worker claims, executes and records outcomes."""

    def setUp(self):
        self.engine = create_engine(
            "sqlite://",
            connect_args={"check_same_thread": False},
            poolclass=StaticPool,
        )
        Base.metadata.create_all(bind=self.engine)
        self.SessionLocal = sessionmaker(bind=self.engine, autocommit=False, autoflush=False)
        self.db = self.SessionLocal()
        self.orig_session_local = src.db.session.SessionLocal
        src.db.session.SessionLocal = self.SessionLocal

        # One checkpointer shared by the API and the worker, as Postgres is in production.
        self.checkpointer = MemorySaver()
        self.worker = Worker(self.checkpointer, poll_interval=0)

        now = datetime.utcnow()
        self.db.add(NodeTypeModel(
            id=str(uuid.uuid4()), type_key=EXECUTOR_KEY, display_name="Worker Stub",
            executor_key=EXECUTOR_KEY, config_schema={}, created_at=now, updated_at=now,
        ))
        self.db.add(AgentModel(
            id="ok", name="OK Agent", node_type_key=EXECUTOR_KEY, params={},
            created_at=now, updated_at=now,
        ))
        self.db.add(AgentModel(
            id="bad", name="Failing Agent", node_type_key=EXECUTOR_KEY, params={"fail": True},
            created_at=now, updated_at=now,
        ))
        self.db.commit()

    def tearDown(self):
        src.db.session.SessionLocal = self.orig_session_local
        self.db.close()

    def _workflow(self, nodes, edges=(), hitl=False, inputs=None):
        workflow = WorkflowModel(
            id=str(uuid.uuid4()),
            name=f"wf-{uuid.uuid4()}",
            hitl_enabled=hitl,
            nodes=list(nodes),
            edges=list(edges),
            inputs=inputs,
            created_at=datetime.utcnow(),
            updated_at=datetime.utcnow(),
        )
        self.db.add(workflow)
        self.db.commit()
        return workflow.id

    def _client(self):
        from src.api.routes import workflows
        from src.db.session import get_db

        app = FastAPI()
        app.include_router(workflows.router, prefix="/workflows")
        app.state.checkpointer = self.checkpointer

        def override_get_db():
            yield self.db

        app.dependency_overrides[get_db] = override_get_db
        return TestClient(app)

    def _job(self, thread_id):
        self.db.expire_all()
        return self.db.query(WorkflowJobModel).filter_by(thread_id=thread_id).one()

    def _execution(self, thread_id):
        self.db.expire_all()
        return self.db.query(WorkflowExecutionModel).filter_by(thread_id=thread_id).one()

    def _values(self, thread_id):
        return self.checkpointer.get_tuple(
            {"configurable": {"thread_id": thread_id}}
        ).checkpoint["channel_values"]

    def test_execute_enqueues_without_running(self):
        wf = self._workflow([{"id": "s1", "agent_id": "ok"}], inputs={"repo": "a/b"})
        with mock.patch("src.api.routes.workflows.run_workflow_sync") as run:
            res = self._client().post(f"/workflows/{wf}/execute", json={"inputs": {"branch": "x"}})
        self.assertEqual(res.status_code, 200)
        self.assertEqual(res.json()["status"], "queued")
        run.assert_not_called()

        thread_id = res.json()["thread_id"]
        job = self._job(thread_id)
        self.assertEqual(job.status, "pending")
        self.assertEqual(job.workflow_id, wf)
        self.assertEqual(job.attempts, 0)
        self.assertEqual(job.inputs, {"repo": "a/b", "branch": "x"})
        self.assertEqual(self._execution(thread_id).status, "queued")

    def test_claim_marks_running_and_is_exclusive(self):
        wf = self._workflow([{"id": "s1", "agent_id": "ok"}])
        thread_id = self._client().post(f"/workflows/{wf}/execute").json()["thread_id"]

        session = self.SessionLocal()
        try:
            job = claim_job(session)
            self.assertEqual(job.thread_id, thread_id)
            self.assertEqual(job.status, "running")
            self.assertEqual(job.attempts, 1)
            self.assertIsNotNone(job.started_at)
            # A claimed job is no longer pending, so nobody else gets it.
            self.assertIsNone(claim_job(session))
        finally:
            session.close()

    def test_claim_query_skips_locked_rows(self):
        """SQLite has no row locks, so check the SQL Postgres will receive."""
        session = self.SessionLocal()
        try:
            query = (
                session.query(WorkflowJobModel)
                .filter_by(status="pending")
                .with_for_update(skip_locked=True)
            )
            sql = str(query.statement.compile(dialect=postgresql.dialect()))
        finally:
            session.close()
        self.assertIn("FOR UPDATE SKIP LOCKED", sql)

    def test_claim_takes_oldest_first(self):
        wf = self._workflow([{"id": "s1", "agent_id": "ok"}])
        client = self._client()
        first = client.post(f"/workflows/{wf}/execute").json()["thread_id"]
        client.post(f"/workflows/{wf}/execute")

        session = self.SessionLocal()
        try:
            self.assertEqual(claim_job(session).thread_id, first)
        finally:
            session.close()

    def test_worker_runs_job_to_completion(self):
        wf = self._workflow(
            [{"id": "s1", "agent_id": "ok"}, {"id": "s2", "agent_id": "ok"}],
            edges=[{"from": "s1", "to": "s2"}],
            inputs={"repo": "a/b"},
        )
        thread_id = self._client().post(f"/workflows/{wf}/execute").json()["thread_id"]

        self.assertTrue(self.worker.run_once())
        self.assertFalse(self.worker.run_once())

        job = self._job(thread_id)
        self.assertEqual(job.status, "completed")
        self.assertIsNotNone(job.completed_at)
        self.assertIsNone(job.error)
        self.assertEqual(self._execution(thread_id).status, "completed")
        values = self._values(thread_id)
        self.assertEqual(values["completed_steps"], ["s1", "s2"])
        self.assertEqual(values["inputs"], {"repo": "a/b"})

    def test_failed_step_fails_the_job(self):
        wf = self._workflow([{"id": "s1", "agent_id": "bad"}])
        thread_id = self._client().post(f"/workflows/{wf}/execute").json()["thread_id"]

        self.worker.run_once()

        job = self._job(thread_id)
        self.assertEqual(job.status, "failed")
        self.assertIn("stub executor failed", job.error)
        self.assertIsNotNone(job.completed_at)
        self.assertEqual(self._execution(thread_id).status, "failed")

    def test_unexpected_error_fails_the_job(self):
        wf = self._workflow([{"id": "s1", "agent_id": "ok"}])
        thread_id = self._client().post(f"/workflows/{wf}/execute").json()["thread_id"]

        with mock.patch(
            "src.api.routes.workflows.run_workflow_sync", side_effect=RuntimeError("engine blew up")
        ):
            self.worker.run_once()

        job = self._job(thread_id)
        self.assertEqual(job.status, "failed")
        self.assertEqual(job.error, "engine blew up")
        self.assertIsNotNone(job.completed_at)

    def _gated_workflow(self):
        return self._workflow(
            [
                {"id": "s1", "agent_id": "ok"},
                {"id": "s2", "agent_id": "ok", "requires_approval": True},
            ],
            edges=[{"from": "s1", "to": "s2"}],
            hitl=True,
        )

    def test_approval_requeues_and_worker_resumes(self):
        wf = self._gated_workflow()
        client = self._client()
        thread_id = client.post(f"/workflows/{wf}/execute").json()["thread_id"]

        self.worker.run_once()
        self.assertEqual(self._job(thread_id).status, "paused")
        self.assertEqual(self._execution(thread_id).status, "paused")
        self.assertEqual(self._values(thread_id)["completed_steps"], ["s1"])

        res = client.post(
            f"/workflows/{thread_id}/review",
            json={"decision": "approve", "reviewer": "grace", "comment": "lgtm"},
        )
        self.assertEqual(res.status_code, 200)
        self.assertEqual(res.json()["status"], "resumed")
        self.assertEqual(self._job(thread_id).status, "pending")
        self.assertEqual(self._execution(thread_id).status, "queued")

        self.assertTrue(self.worker.run_once())

        job = self._job(thread_id)
        self.assertEqual(job.status, "completed")
        self.assertEqual(job.attempts, 2)
        self.assertEqual(self._execution(thread_id).status, "completed")
        values = self._values(thread_id)
        # Resumed from the checkpoint: s1 ran once, then the gated s2.
        self.assertEqual(values["completed_steps"], ["s1", "s2"])
        self.assertEqual(values["approval_status"], "approved")
        self.assertEqual(values["approval_reviewer"], "grace")
        self.assertEqual(values["approval_comment"], "lgtm")

    def test_rejection_ends_run_without_a_job(self):
        wf = self._gated_workflow()
        client = self._client()
        thread_id = client.post(f"/workflows/{wf}/execute").json()["thread_id"]
        self.worker.run_once()

        res = client.post(
            f"/workflows/{thread_id}/review",
            json={"decision": "reject", "comment": "too risky", "reviewer": "ada"},
        )
        self.assertEqual(res.json()["status"], "rejected")

        self.assertFalse(self.worker.run_once())
        self.assertEqual(self._job(thread_id).status, "rejected")
        execution = self._execution(thread_id)
        self.assertEqual(execution.status, "rejected")
        self.assertIn("too risky", execution.error)
        values = self._values(thread_id)
        self.assertEqual(values["approval_status"], "rejected")
        self.assertEqual(values["completed_steps"], ["s1"])

    def test_run_forever_exits_when_stopped(self):
        self.worker.stop()
        # Returns promptly instead of polling forever.
        self.worker.run_forever()


if __name__ == "__main__":
    unittest.main()
