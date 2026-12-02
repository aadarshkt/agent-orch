"""Per-tenant limits checked before work is accepted. Milestone 1."""
import uuid

from sqlalchemy.orm import Session


class QuotaExceeded(Exception):
    pass


def check_can_submit(db: Session, tenant_id: uuid.UUID, trial_count: int, estimated_usd: float) -> None:
    """Raise QuotaExceeded if queuing `trial_count` more trials breaks a limit.

    Limits to enforce: the tenant's monthly budget (spent this month plus the
    estimate) and a cap on queued trials (pick one, e.g. 100k, so a runaway
    script can't fill the table). Concurrency is NOT checked here: queued
    work is fine, the scheduler enforces how much runs at once.
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 1")
