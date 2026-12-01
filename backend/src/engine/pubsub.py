"""
Run event bus.

Every published event is first written to `execution_events`; the row id is
the event's SSE id. That makes a stream replayable: a client that reconnects
sends the last id it saw and gets everything after it from the table.

In-memory subscriber queues still carry events to streams in the same process
straight away. Runs executed by the worker daemon publish from another process,
so their events reach the API only through the table, which the stream tails.
"""
import asyncio
from collections import defaultdict
from datetime import datetime
from typing import Optional


class EventBus:
    def __init__(self):
        # thread_id -> [(queue, the loop that owns it)]
        self.subscribers = defaultdict(list)

    async def subscribe(self, thread_id: str) -> asyncio.Queue:
        queue = asyncio.Queue()
        self.subscribers[thread_id].append((queue, asyncio.get_running_loop()))
        return queue

    def unsubscribe(self, thread_id: str, queue: asyncio.Queue):
        self.subscribers[thread_id] = [
            (q, loop) for q, loop in self.subscribers[thread_id] if q is not queue
        ]
        if not self.subscribers[thread_id]:
            del self.subscribers[thread_id]

    def _persist(self, thread_id: str, event_data: dict) -> Optional[int]:
        """Store the event and return its id, or None if it couldn't be stored.

        A failed write is logged rather than raised: losing an event from the
        replay log must not fail the run that emitted it.
        """
        from src.db import session as db_session
        from src.db.models import ExecutionEventModel

        db = db_session.SessionLocal()
        try:
            row = ExecutionEventModel(
                thread_id=thread_id,
                event_type=str(event_data.get("event", "message")),
                data=event_data,
                created_at=datetime.utcnow(),
            )
            db.add(row)
            # Read the id at flush: after commit the row is expired, and
            # reading it would cost another round trip that can fail.
            db.flush()
            event_id = row.id
            db.commit()
            return event_id
        except Exception as e:
            db.rollback()
            print(f"Failed to persist event for {thread_id}: {e}")
            return None
        finally:
            db.close()

    def _fan_out(self, thread_id: str, event_data: dict) -> None:
        # Publishers run on executor threads with their own event loops, so
        # each queue is fed through the loop that owns it.
        for queue, loop in list(self.subscribers.get(thread_id, ())):
            try:
                loop.call_soon_threadsafe(queue.put_nowait, event_data)
            except RuntimeError:
                # The subscriber's loop has closed; its stream is gone.
                pass

    def _publish(self, thread_id: str, event_data: dict) -> dict:
        # Stamped once here so a replayed event shows when it happened, not
        # when a client happened to receive it.
        event_data = {"ts": datetime.utcnow().isoformat() + "Z", **event_data}
        event_id = self._persist(thread_id, event_data)
        event = {**event_data, "id": event_id} if event_id is not None else dict(event_data)
        self._fan_out(thread_id, event)
        return event

    async def publish(self, thread_id: str, event_data: dict) -> dict:
        return self._publish(thread_id, event_data)

    def publish_sync(self, thread_id: str, event_data: dict, loop: asyncio.AbstractEventLoop = None) -> dict:
        """For publishing from synchronous threads.

        `loop` is accepted for older callers; each subscriber's own loop is
        used for delivery.
        """
        return self._publish(thread_id, event_data)


event_bus = EventBus()
