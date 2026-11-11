from fastapi import APIRouter, Request
from sse_starlette.sse import EventSourceResponse
from typing import List, Optional
import asyncio
import json

from src.db import session as db_session
from src.db.models import ExecutionEventModel, WorkflowExecutionModel
from src.engine.pubsub import event_bus

router = APIRouter()

TERMINAL_STATUSES = ("completed", "failed", "rejected")

# How often a live stream checks the table for events written by the worker
# process, and how long it may stay silent before sending a keep-alive.
POLL_INTERVAL_SECONDS = 1.0
KEEPALIVE_SECONDS = 15.0


def _events_after(thread_id: str, last_id: int) -> List[ExecutionEventModel]:
    db = db_session.SessionLocal()
    try:
        return (
            db.query(ExecutionEventModel)
            .filter(
                ExecutionEventModel.thread_id == thread_id,
                ExecutionEventModel.id > last_id,
            )
            .order_by(ExecutionEventModel.id.asc())
            .all()
        )
    finally:
        db.close()


def _run_status(thread_id: str) -> Optional[str]:
    db = db_session.SessionLocal()
    try:
        row = (
            db.query(WorkflowExecutionModel.status)
            .filter(WorkflowExecutionModel.thread_id == thread_id)
            .first()
        )
        return row[0] if row else None
    finally:
        db.close()


def _sse(evt: ExecutionEventModel) -> dict:
    return {"id": str(evt.id), "data": json.dumps({**(evt.data or {}), "id": evt.id})}


async def event_generator(request: Request, thread_id: str, last_event_id: Optional[int] = None):
    # Subscribe before reading history, so an event published in between is
    # caught by the queue rather than missed by both.
    queue = await event_bus.subscribe(thread_id)
    last_seen = last_event_id or 0

    try:
        for evt in _events_after(thread_id, last_seen):
            yield _sse(evt)
            last_seen = evt.id

        if _run_status(thread_id) in TERMINAL_STATUSES:
            return

        idle = 0.0
        terminal_seen = False
        while True:
            if await request.is_disconnected():
                break

            try:
                event = await asyncio.wait_for(queue.get(), timeout=POLL_INTERVAL_SECONDS)
            except asyncio.TimeoutError:
                event = None

            if event is not None and event.get("id") is None:
                # Not stored, so the table can't replay it; pass it straight on.
                idle = 0.0
                yield {"data": json.dumps(event)}
                continue
            if event is not None and event["id"] <= last_seen:
                continue

            # The table is the source of order: it holds this event and any the
            # worker process wrote that never touched this process's queue.
            caught_up = _events_after(thread_id, last_seen)
            for evt in caught_up:
                yield _sse(evt)
                last_seen = evt.id
            if caught_up:
                idle = 0.0

            if _run_status(thread_id) in TERMINAL_STATUSES:
                # A run's final event is published just after its status is
                # set, so take one more pass before closing.
                if terminal_seen:
                    break
                terminal_seen = True

            if event is None:
                idle += POLL_INTERVAL_SECONDS
                if idle >= KEEPALIVE_SECONDS:
                    idle = 0.0
                    yield {"data": json.dumps({"event": "ping", "data": "keep-alive"})}
    finally:
        event_bus.unsubscribe(thread_id, queue)


def _parse_event_id(raw: Optional[str]) -> Optional[int]:
    try:
        return int(raw) if raw else None
    except ValueError:
        return None


@router.get("/stream")
async def stream_events(request: Request, thread_id: str, last_event_id: Optional[int] = None):
    """Stream a run's events, replaying any the client hasn't seen.

    The resume point is `last_event_id`, or the `Last-Event-ID` header that
    browsers send when an EventSource reconnects. Without either, the whole
    history is replayed. A finished run's stream closes after its history.
    """
    if last_event_id is None:
        last_event_id = _parse_event_id(request.headers.get("last-event-id"))
    return EventSourceResponse(event_generator(request, thread_id, last_event_id))
