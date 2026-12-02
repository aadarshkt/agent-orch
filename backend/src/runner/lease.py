"""
Trial leases: how runners take work without stepping on each other.

A runner claims queued trials with SELECT ... FOR UPDATE SKIP LOCKED, sets
`lease_owner` and `lease_expires_at`, and must renew before the lease runs
out. If it dies, the reaper sees the expired lease and requeues the trial
(an infra failure, so `attempts` counts it against `max_attempts`).

These run against Postgres; SKIP LOCKED has no SQLite equivalent, so the spec
tests for this module need TEST_DATABASE_URL. Milestone 4.
"""
import uuid
from dataclasses import dataclass
from datetime import datetime
from typing import List, Optional

from sqlalchemy.orm import Session

from src.db.models import Trial

LEASE_SECONDS = 60


@dataclass(frozen=True)
class Outcome:
    status: str                  # succeeded | failed | cancelled
    failure_kind: Optional[str] = None
    error: Optional[str] = None
    exit_code: Optional[int] = None


def claim(db: Session, runner_id: str, limit: int, now: datetime,
          lease_seconds: int = LEASE_SECONDS) -> List[Trial]:
    """Lease up to `limit` queued trials to `runner_id`.

    Requirements (each has a spec test):
    - two runners claiming at once never get the same trial;
    - a tenant never exceeds tenants.max_concurrent_trials leased+running;
    - fair across tenants: one tenant's 100k queued trials must not starve
      another tenant's 1 (hint: a window function ranking each tenant's
      queued trials, then ordering by that rank);
    - within a tenant: higher priority first, then oldest queued_at;
    - claimed trials get status=leased, attempts+1, lease fields set.
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 4")


def renew(db: Session, runner_id: str, trial_ids: List[uuid.UUID], now: datetime,
          lease_seconds: int = LEASE_SECONDS) -> List[uuid.UUID]:
    """Extend leases this runner still holds. Returns the ids it has LOST
    (reaped, or cancel_requested) so the runner stops those sandboxes."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 4")


def complete(db: Session, runner_id: str, trial_id: uuid.UUID, outcome: Outcome,
             now: datetime) -> bool:
    """Record a final outcome, only if `runner_id` still holds the lease.

    Returns False when it doesn't: the trial was reaped and maybe re-run
    elsewhere, so this late result must be dropped, not written over the new
    attempt (the classic zombie-worker bug)."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 4")


def reap_expired(db: Session, now: datetime) -> int:
    """Requeue trials whose lease expired; fail them (infra) when out of
    attempts. Safe to run from every runner at once. Returns rows touched."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 4")
