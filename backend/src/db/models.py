"""
Database schema.

Control-plane metadata lives here. Every tenant-owned row carries `tenant_id`;
queries must always filter on it (the API does it through the Principal), and
Postgres row-level security is the second wall behind that (see
docs/BUILD_GUIDE.md, milestone 1).

High-volume trace data (trial_events, llm_calls) is written through
src/telemetry/sink.py, never row by row from request handlers, so it can move
to a columnar store later without touching callers.
"""
import uuid
from datetime import datetime, timezone
from decimal import Decimal
from typing import Any, Optional

from sqlalchemy import (
    JSON,
    BigInteger,
    Boolean,
    DateTime,
    Float,
    ForeignKey,
    Index,
    Integer,
    LargeBinary,
    Numeric,
    String,
    Text,
    UniqueConstraint,
    Uuid,
)
from sqlalchemy.dialects.postgresql import JSONB
from sqlalchemy.orm import DeclarativeBase, Mapped, mapped_column

Json = JSON().with_variant(JSONB(), "postgresql")
Money = Numeric(12, 6)
BigId = BigInteger().with_variant(Integer, "sqlite")


def utcnow() -> datetime:
    return datetime.now(timezone.utc)


class Base(DeclarativeBase):
    pass


def _id() -> Mapped[uuid.UUID]:
    return mapped_column(Uuid, primary_key=True, default=uuid.uuid4)


def _tenant() -> Mapped[uuid.UUID]:
    return mapped_column(Uuid, ForeignKey("tenants.id", ondelete="CASCADE"), index=True)


def _created() -> Mapped[datetime]:
    return mapped_column(DateTime(timezone=True), default=utcnow)


# ── Tenancy ──────────────────────────────────────────────────────────────


class Tenant(Base):
    __tablename__ = "tenants"
    id: Mapped[uuid.UUID] = _id()
    slug: Mapped[str] = mapped_column(String(64), unique=True)
    name: Mapped[str] = mapped_column(String(200))
    # Quotas. The scheduler never runs more than this many of the tenant's
    # trials at once, however many it has queued.
    max_concurrent_trials: Mapped[int] = mapped_column(Integer, default=50)
    monthly_budget_usd: Mapped[Optional[Decimal]] = mapped_column(Money, nullable=True)
    created_at: Mapped[datetime] = _created()


class User(Base):
    __tablename__ = "users"
    id: Mapped[uuid.UUID] = _id()
    email: Mapped[str] = mapped_column(String(320), unique=True)
    name: Mapped[Optional[str]] = mapped_column(String(200), nullable=True)
    created_at: Mapped[datetime] = _created()


class Membership(Base):
    __tablename__ = "memberships"
    tenant_id: Mapped[uuid.UUID] = mapped_column(
        Uuid, ForeignKey("tenants.id", ondelete="CASCADE"), primary_key=True
    )
    user_id: Mapped[uuid.UUID] = mapped_column(
        Uuid, ForeignKey("users.id", ondelete="CASCADE"), primary_key=True
    )
    role: Mapped[str] = mapped_column(String(16), default="member")  # owner | member | viewer


class ApiKey(Base):
    """A credential for the API and CLI. Only a hash of the secret is stored.

    The key is shown once as `ak_<prefix>_<secret>`; `prefix` finds the row
    without scanning, and `key_hash` verifies the secret.
    """
    __tablename__ = "api_keys"
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    user_id: Mapped[Optional[uuid.UUID]] = mapped_column(
        Uuid, ForeignKey("users.id", ondelete="SET NULL"), nullable=True
    )
    name: Mapped[str] = mapped_column(String(200))
    prefix: Mapped[str] = mapped_column(String(16), unique=True)
    key_hash: Mapped[str] = mapped_column(String(200))
    role: Mapped[str] = mapped_column(String(16), default="member")
    created_at: Mapped[datetime] = _created()
    last_used_at: Mapped[Optional[datetime]] = mapped_column(DateTime(timezone=True), nullable=True)
    revoked_at: Mapped[Optional[datetime]] = mapped_column(DateTime(timezone=True), nullable=True)


class Secret(Base):
    """A tenant secret (provider API key, GitHub token), encrypted at rest."""
    __tablename__ = "secrets"
    __table_args__ = (UniqueConstraint("tenant_id", "name"),)
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    name: Mapped[str] = mapped_column(String(200))
    ciphertext: Mapped[bytes] = mapped_column(LargeBinary)
    created_at: Mapped[datetime] = _created()
    updated_at: Mapped[datetime] = mapped_column(DateTime(timezone=True), default=utcnow, onupdate=utcnow)


# ── Definitions ──────────────────────────────────────────────────────────


class Runtime(Base):
    """A tenant's agent harness image (see config.schema.RuntimeSpec)."""
    __tablename__ = "runtimes"
    __table_args__ = (UniqueConstraint("tenant_id", "name"),)
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    name: Mapped[str] = mapped_column(String(200))
    spec: Mapped[dict] = mapped_column(Json)
    # Resolved when first used, so every trial of an experiment runs the
    # same bytes even if the tag moves.
    image_digest: Mapped[Optional[str]] = mapped_column(String(100), nullable=True)
    created_at: Mapped[datetime] = _created()


class TaskSet(Base):
    __tablename__ = "task_sets"
    __table_args__ = (UniqueConstraint("tenant_id", "name", "version"),)
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    name: Mapped[str] = mapped_column(String(200))
    version: Mapped[str] = mapped_column(String(64))   # content hash of its tasks
    created_at: Mapped[datetime] = _created()


class Task(Base):
    __tablename__ = "tasks"
    __table_args__ = (UniqueConstraint("task_set_id", "external_id"),)
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    task_set_id: Mapped[uuid.UUID] = mapped_column(
        Uuid, ForeignKey("task_sets.id", ondelete="CASCADE"), index=True
    )
    external_id: Mapped[str] = mapped_column(String(128))   # TaskSpec.id
    spec: Mapped[dict] = mapped_column(Json)
    spec_hash: Mapped[str] = mapped_column(String(64))


# ── Execution ────────────────────────────────────────────────────────────


class Experiment(Base):
    __tablename__ = "experiments"
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    name: Mapped[str] = mapped_column(String(200))
    spec: Mapped[dict] = mapped_column(Json)
    spec_hash: Mapped[str] = mapped_column(String(64))
    task_set_id: Mapped[uuid.UUID] = mapped_column(Uuid, ForeignKey("task_sets.id"))
    # queued | running | finished | cancelled
    status: Mapped[str] = mapped_column(String(16), default="queued")
    created_by: Mapped[Optional[uuid.UUID]] = mapped_column(Uuid, nullable=True)
    created_at: Mapped[datetime] = _created()
    finished_at: Mapped[Optional[datetime]] = mapped_column(DateTime(timezone=True), nullable=True)


class Trial(Base):
    """One sandboxed agent run: task × agent × model × seed.

    Lifecycle: queued -> leased -> running -> succeeded | failed | cancelled.
    A runner holds a trial through a lease it must keep renewing; a lease that
    expires (the runner died) puts the trial back to queued, until
    `attempts` reaches `max_attempts`.

    `failure_kind` keeps infrastructure out of model scores:
      infra    image pull, sandbox crash, lost lease: never the model's fault
      agent    the harness exited non-zero or produced nothing gradable
      timeout  ran past limits.timeout
      budget   the gateway cut it off at the cost limit
    """
    __tablename__ = "trials"
    __table_args__ = (
        Index("ix_trials_claim", "status", "priority", "queued_at"),
        Index("ix_trials_lease", "status", "lease_expires_at"),
        Index("ix_trials_experiment", "experiment_id", "status"),
    )
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    experiment_id: Mapped[uuid.UUID] = mapped_column(
        Uuid, ForeignKey("experiments.id", ondelete="CASCADE")
    )
    task_id: Mapped[uuid.UUID] = mapped_column(Uuid, ForeignKey("tasks.id"))
    agent_name: Mapped[str] = mapped_column(String(200))
    runtime_name: Mapped[str] = mapped_column(String(200))
    model: Mapped[str] = mapped_column(String(200))
    seed: Mapped[int] = mapped_column(Integer, default=0)
    fingerprint: Mapped[str] = mapped_column(String(64), index=True)
    plan: Mapped[dict] = mapped_column(Json)   # the expanded TrialPlan

    status: Mapped[str] = mapped_column(String(16), default="queued")
    failure_kind: Mapped[Optional[str]] = mapped_column(String(16), nullable=True)
    error: Mapped[Optional[str]] = mapped_column(Text, nullable=True)
    exit_code: Mapped[Optional[int]] = mapped_column(Integer, nullable=True)
    priority: Mapped[int] = mapped_column(Integer, default=0)
    attempts: Mapped[int] = mapped_column(Integer, default=0)
    max_attempts: Mapped[int] = mapped_column(Integer, default=3)
    cancel_requested: Mapped[bool] = mapped_column(Boolean, default=False)

    lease_owner: Mapped[Optional[str]] = mapped_column(String(200), nullable=True)
    lease_expires_at: Mapped[Optional[datetime]] = mapped_column(DateTime(timezone=True), nullable=True)

    queued_at: Mapped[datetime] = _created()
    started_at: Mapped[Optional[datetime]] = mapped_column(DateTime(timezone=True), nullable=True)
    finished_at: Mapped[Optional[datetime]] = mapped_column(DateTime(timezone=True), nullable=True)

    cost_usd: Mapped[Decimal] = mapped_column(Money, default=Decimal("0"))
    input_tokens: Mapped[int] = mapped_column(BigInteger, default=0)
    output_tokens: Mapped[int] = mapped_column(BigInteger, default=0)
    llm_calls: Mapped[int] = mapped_column(Integer, default=0)
    score: Mapped[Optional[float]] = mapped_column(Float, nullable=True)


class GatewayKey(Base):
    """A per-trial model key. The sandbox holds this, never a provider key.

    Valid only while the trial runs; the gateway maps it to the tenant's real
    provider key and charges the trial's budget.
    """
    __tablename__ = "gateway_keys"
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    trial_id: Mapped[uuid.UUID] = mapped_column(
        Uuid, ForeignKey("trials.id", ondelete="CASCADE"), index=True
    )
    prefix: Mapped[str] = mapped_column(String(16), unique=True)
    key_hash: Mapped[str] = mapped_column(String(200))
    budget_usd: Mapped[Optional[Decimal]] = mapped_column(Money, nullable=True)
    expires_at: Mapped[datetime] = mapped_column(DateTime(timezone=True))
    revoked_at: Mapped[Optional[datetime]] = mapped_column(DateTime(timezone=True), nullable=True)


class Grade(Base):
    __tablename__ = "grades"
    __table_args__ = (UniqueConstraint("trial_id", "grader"),)
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    trial_id: Mapped[uuid.UUID] = mapped_column(Uuid, ForeignKey("trials.id", ondelete="CASCADE"))
    grader: Mapped[str] = mapped_column(String(200))
    passed: Mapped[Optional[bool]] = mapped_column(Boolean, nullable=True)
    score: Mapped[Optional[float]] = mapped_column(Float, nullable=True)
    details: Mapped[dict] = mapped_column(Json, default=dict)
    created_at: Mapped[datetime] = _created()


class Artifact(Base):
    __tablename__ = "artifacts"
    __table_args__ = (UniqueConstraint("trial_id", "name"),)
    id: Mapped[uuid.UUID] = _id()
    tenant_id: Mapped[uuid.UUID] = _tenant()
    trial_id: Mapped[uuid.UUID] = mapped_column(Uuid, ForeignKey("trials.id", ondelete="CASCADE"))
    name: Mapped[str] = mapped_column(String(500))
    size: Mapped[int] = mapped_column(BigInteger)
    storage_key: Mapped[str] = mapped_column(String(1000))
    created_at: Mapped[datetime] = _created()


# ── Trace data (written through telemetry.sink) ─────────────────────────


class TrialEvent(Base):
    """Lifecycle and log events of one trial, ordered by `seq` within it."""
    __tablename__ = "trial_events"
    __table_args__ = (Index("ix_trial_events_trial_seq", "trial_id", "seq"),)
    id: Mapped[int] = mapped_column(BigId, primary_key=True, autoincrement=True)
    tenant_id: Mapped[uuid.UUID] = mapped_column(Uuid, index=True)
    trial_id: Mapped[uuid.UUID] = mapped_column(Uuid)
    seq: Mapped[int] = mapped_column(Integer)
    ts: Mapped[datetime] = mapped_column(DateTime(timezone=True))
    kind: Mapped[str] = mapped_column(String(32))   # status | log | tool | note
    data: Mapped[Any] = mapped_column(Json)


class LlmCall(Base):
    """One model request the gateway proxied. Bodies live in object storage."""
    __tablename__ = "llm_calls"
    __table_args__ = (Index("ix_llm_calls_trial_seq", "trial_id", "seq"),)
    id: Mapped[int] = mapped_column(BigId, primary_key=True, autoincrement=True)
    tenant_id: Mapped[uuid.UUID] = mapped_column(Uuid, index=True)
    trial_id: Mapped[uuid.UUID] = mapped_column(Uuid)
    seq: Mapped[int] = mapped_column(Integer)
    provider: Mapped[str] = mapped_column(String(32))
    model: Mapped[str] = mapped_column(String(200))
    started_at: Mapped[datetime] = mapped_column(DateTime(timezone=True))
    duration_ms: Mapped[int] = mapped_column(Integer)
    status_code: Mapped[int] = mapped_column(Integer)
    input_tokens: Mapped[int] = mapped_column(Integer, default=0)
    output_tokens: Mapped[int] = mapped_column(Integer, default=0)
    cost_usd: Mapped[Decimal] = mapped_column(Money, default=Decimal("0"))
    stop_reason: Mapped[Optional[str]] = mapped_column(String(64), nullable=True)
    tool_calls: Mapped[Any] = mapped_column(Json, default=list)   # [{name, args_preview}]
    request_key: Mapped[Optional[str]] = mapped_column(String(1000), nullable=True)
    response_key: Mapped[Optional[str]] = mapped_column(String(1000), nullable=True)
    error: Mapped[Optional[str]] = mapped_column(Text, nullable=True)


# ── Fleet ────────────────────────────────────────────────────────────────


class Runner(Base):
    """A data-plane host process. Silent past its heartbeat window = dead."""
    __tablename__ = "runners"
    id: Mapped[str] = mapped_column(String(200), primary_key=True)
    host: Mapped[str] = mapped_column(String(255))
    version: Mapped[str] = mapped_column(String(64), default="dev")
    capacity: Mapped[int] = mapped_column(Integer)
    running: Mapped[int] = mapped_column(Integer, default=0)
    labels: Mapped[dict] = mapped_column(Json, default=dict)
    started_at: Mapped[datetime] = _created()
    last_heartbeat_at: Mapped[datetime] = _created()
