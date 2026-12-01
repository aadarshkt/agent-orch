import asyncio
import json
import os
import tempfile
import threading
import unittest
import uuid
from datetime import datetime
from unittest import mock

from fastapi import FastAPI
from fastapi.testclient import TestClient
from sqlalchemy import create_engine
from sqlalchemy.orm import sessionmaker

import src.db.session
from src.api.routes import events
from src.db.models import Base, ExecutionEventModel, WorkflowExecutionModel
from src.engine.pubsub import EventBus


class FakeRequest:
    def __init__(self, headers=None):
        self.headers = headers or {}

    async def is_disconnected(self):
        return False


class TestReplayableEvents(unittest.TestCase):
    def setUp(self):
        # A file, not ":memory:" on one shared connection: the stream and the
        # publishers run on different threads and need separate connections,
        # as they get from the Postgres pool in production.
        fd, path = tempfile.mkstemp(suffix=".db")
        os.close(fd)
        self.addCleanup(os.remove, path)
        self.engine = create_engine(
            f"sqlite:///{path}", connect_args={"check_same_thread": False}
        )
        self.addCleanup(self.engine.dispose)
        Base.metadata.create_all(bind=self.engine)
        self.SessionLocal = sessionmaker(bind=self.engine, autocommit=False, autoflush=False)
        self.orig_session_local = src.db.session.SessionLocal
        src.db.session.SessionLocal = self.SessionLocal

        # A fresh bus per test, swapped in where the stream route reads it.
        self.bus = EventBus()
        patches = [
            mock.patch.object(events, "event_bus", self.bus),
            mock.patch.object(events, "POLL_INTERVAL_SECONDS", 0.02),
        ]
        for p in patches:
            p.start()
            self.addCleanup(p.stop)

        self.thread_id = str(uuid.uuid4())

    def tearDown(self):
        src.db.session.SessionLocal = self.orig_session_local

    def _execution(self, status):
        db = self.SessionLocal()
        try:
            db.add(WorkflowExecutionModel(
                id=str(uuid.uuid4()),
                thread_id=self.thread_id,
                workflow_id="wf",
                status=status,
                created_at=datetime.utcnow(),
                updated_at=datetime.utcnow(),
            ))
            db.commit()
        finally:
            db.close()

    def _set_status(self, status):
        db = self.SessionLocal()
        try:
            db.query(WorkflowExecutionModel).filter_by(thread_id=self.thread_id).update(
                {"status": status}
            )
            db.commit()
        finally:
            db.close()

    def _publish(self, *names):
        return [self.bus.publish_sync(self.thread_id, {"event": n, "data": n}) for n in names]

    def _collect(self, last_event_id=None, during=None, timeout=5.0):
        """Run the stream to completion; `during` runs on a thread once it starts."""

        async def run():
            gen = events.event_generator(FakeRequest(), self.thread_id, last_event_id)
            out = []
            if during:
                threading.Thread(target=during, daemon=True).start()
            async for item in gen:
                out.append(item)
            return out

        return asyncio.run(asyncio.wait_for(run(), timeout))

    @staticmethod
    def _names(items):
        return [json.loads(i["data"])["event"] for i in items]

    def test_published_events_are_persisted_with_ids(self):
        first, second = self._publish("start", "agent")
        self.assertLess(first["id"], second["id"])

        db = self.SessionLocal()
        try:
            rows = db.query(ExecutionEventModel).order_by(ExecutionEventModel.id).all()
        finally:
            db.close()
        self.assertEqual([r.id for r in rows], [first["id"], second["id"]])
        self.assertEqual([r.event_type for r in rows], ["start", "agent"])
        self.assertEqual(rows[0].thread_id, self.thread_id)
        self.assertEqual(rows[0].data["event"], "start")
        self.assertEqual(rows[0].data["data"], "start")
        # Stamped at publish, so a replay shows when the event happened.
        self.assertTrue(rows[0].data["ts"].endswith("Z"))

    def test_async_publish_persists_too(self):
        event = asyncio.run(self.bus.publish(self.thread_id, {"event": "agent", "data": "x"}))
        self.assertIsNotNone(event["id"])

    def test_subscribers_receive_events_with_ids(self):
        async def run():
            queue = await self.bus.subscribe(self.thread_id)
            # Published from another thread, as executors do.
            published = await asyncio.to_thread(
                self.bus.publish_sync, self.thread_id, {"event": "agent", "data": "x"}
            )
            received = await asyncio.wait_for(queue.get(), 1)
            self.bus.unsubscribe(self.thread_id, queue)
            return published, received

        published, received = asyncio.run(run())
        self.assertEqual(received["id"], published["id"])
        self.assertNotIn(self.thread_id, self.bus.subscribers)

    def test_persist_failure_does_not_raise(self):
        src.db.session.SessionLocal = mock.Mock(side_effect=None)
        src.db.session.SessionLocal.return_value.commit.side_effect = RuntimeError("db down")
        event = self.bus.publish_sync(self.thread_id, {"event": "agent", "data": "x"})
        self.assertNotIn("id", event)

    def test_full_replay_on_reconnect(self):
        self._execution("completed")
        published = self._publish("start", "agent", "complete")

        items = self._collect()
        self.assertEqual(self._names(items), ["start", "agent", "complete"])
        self.assertEqual([i["id"] for i in items], [str(e["id"]) for e in published])
        self.assertEqual(json.loads(items[0]["data"])["id"], published[0]["id"])

    def test_partial_replay_from_last_event_id(self):
        self._execution("completed")
        first, _, _ = self._publish("start", "agent", "complete")

        items = self._collect(last_event_id=first["id"])
        self.assertEqual(self._names(items), ["agent", "complete"])

    def test_last_event_id_header_and_query_param(self):
        self._execution("completed")
        first, second, _ = self._publish("start", "agent", "complete")

        app = FastAPI()
        app.include_router(events.router, prefix="/events")
        client = TestClient(app)

        def stream_ids(**kwargs):
            res = client.get("/events/stream", **kwargs)
            self.assertEqual(res.status_code, 200)
            return [
                int(line.split(":", 1)[1].strip())
                for line in res.text.splitlines()
                if line.startswith("id:")
            ]

        third = second["id"] + 1
        self.assertEqual(
            stream_ids(params={"thread_id": self.thread_id},
                       headers={"Last-Event-ID": str(first["id"])}),
            [second["id"], third],
        )
        # The query param wins over the header.
        self.assertEqual(
            stream_ids(params={"thread_id": self.thread_id, "last_event_id": second["id"]},
                       headers={"Last-Event-ID": str(first["id"])}),
            [third],
        )

    def test_finished_run_closes_after_history(self):
        for status in ("completed", "failed", "rejected"):
            with self.subTest(status=status):
                self.thread_id = str(uuid.uuid4())
                self._execution(status)
                self._publish("start")
                self.assertEqual(self._names(self._collect()), ["start"])

    def test_finished_run_with_nothing_new_closes_empty(self):
        self._execution("completed")
        _, last = self._publish("start", "complete")
        self.assertEqual(self._collect(last_event_id=last["id"]), [])

    def test_live_run_streams_until_it_finishes(self):
        self._execution("running")
        self._publish("start")

        def run_finishes():
            import time
            time.sleep(0.05)
            self._publish("agent")
            self._set_status("completed")
            self._publish("complete")

        items = self._collect(during=run_finishes)
        self.assertEqual(self._names(items), ["start", "agent", "complete"])
        ids = [int(i["id"]) for i in items]
        self.assertEqual(ids, sorted(set(ids)))

    def test_live_events_from_another_process_are_tailed(self):
        """The worker writes events in its own process, so they arrive only
        through the table, never through this process's queues."""
        self._execution("running")

        def worker_writes():
            import time
            time.sleep(0.05)
            other_bus = EventBus()  # no subscribers, like the worker's
            other_bus.publish_sync(self.thread_id, {"event": "agent", "data": "from worker"})
            self._set_status("completed")
            other_bus.publish_sync(self.thread_id, {"event": "complete", "data": "done"})

        self.assertEqual(self._names(self._collect(during=worker_writes)), ["agent", "complete"])

    def test_live_event_already_replayed_is_not_repeated(self):
        self._execution("running")

        async def run():
            gen = events.event_generator(FakeRequest(), self.thread_id, None)
            first = await gen.__anext__()  # replayed from the table
            # The same event arriving on the queue must be dropped.
            for queue, _ in self.bus.subscribers[self.thread_id]:
                queue.put_nowait({**json.loads(first["data"])})
            self._set_status("completed")
            rest = [item async for item in gen]
            return [first] + rest

        self._publish("start")
        items = asyncio.run(asyncio.wait_for(run(), 5))
        self.assertEqual(self._names(items), ["start"])


if __name__ == "__main__":
    unittest.main()
