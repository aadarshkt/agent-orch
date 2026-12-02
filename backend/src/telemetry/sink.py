"""
Trace data: what happened inside a trial, at volume.

At 1000 sandboxes each printing a few lines a second, writing one row per
line (what the old event bus did) is thousands of commits a second. Callers
emit into a TraceSink instead; the sink batches. Today that's Postgres; later
it can be ClickHouse or object storage without touching any caller.
"""
import uuid
from dataclasses import dataclass, field
from datetime import datetime
from decimal import Decimal
from typing import Any, List, Optional, Protocol


@dataclass(frozen=True)
class TrialEventRecord:
    tenant_id: uuid.UUID
    trial_id: uuid.UUID
    seq: int
    ts: datetime
    kind: str        # status | log | tool | note
    data: Any


@dataclass(frozen=True)
class LlmCallRecord:
    tenant_id: uuid.UUID
    trial_id: uuid.UUID
    seq: int
    provider: str
    model: str
    started_at: datetime
    duration_ms: int
    status_code: int
    input_tokens: int = 0
    output_tokens: int = 0
    cost_usd: Decimal = Decimal("0")
    stop_reason: Optional[str] = None
    tool_calls: List[dict] = field(default_factory=list)
    request_key: Optional[str] = None
    response_key: Optional[str] = None
    error: Optional[str] = None


class TraceSink(Protocol):
    def emit(self, event: TrialEventRecord) -> None:
        """Queue an event. Must not block on I/O and must not raise: losing a
        log line is better than failing the trial that printed it."""

    def emit_llm_call(self, call: LlmCallRecord) -> None:
        """Queue a model-call record, same rules as emit()."""

    async def flush(self) -> None:
        """Write everything queued so far."""


class MemorySink:
    """Keeps everything in lists. For tests."""

    def __init__(self):
        self.events: List[TrialEventRecord] = []
        self.llm_calls: List[LlmCallRecord] = []

    def emit(self, event: TrialEventRecord) -> None:
        self.events.append(event)

    def emit_llm_call(self, call: LlmCallRecord) -> None:
        self.llm_calls.append(call)

    async def flush(self) -> None:
        pass


class PostgresBatchSink:
    """Buffers records and writes them in batches.

    Design it around two triggers: flush when the buffer reaches N records or
    T milliseconds have passed, whichever comes first. Decide what happens
    when the database is slow and the buffer keeps growing (bound it, and
    drop log lines before status events). Milestone 5.
    """

    def emit(self, event: TrialEventRecord) -> None:
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 5")

    def emit_llm_call(self, call: LlmCallRecord) -> None:
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 5")

    async def flush(self) -> None:
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 5")
