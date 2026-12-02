"""Turning a submitted experiment into stored, queued trials. Milestone 2."""
import uuid
from typing import List

from sqlalchemy.orm import Session

from src.config.schema import ExperimentSpec, TaskSpec
from src.db.models import Experiment
from src.tenancy.principal import Principal


def submit_experiment(
    db: Session, principal: Principal, spec: ExperimentSpec, tasks: List[TaskSpec]
) -> Experiment:
    """Store the experiment, its task set and every trial, in ONE transaction.

    Steps: upsert the spec's inline runtimes for the tenant; get-or-create the
    TaskSet by content hash (same tasks -> same set, so results compare);
    expand(); check_can_submit(); bulk-insert trials as `queued`.

    At 100k trials, row-by-row `db.add` is far too slow. Look at
    `db.execute(insert(Trial), [dicts...])` (SQLAlchemy bulk insert) and
    measure the difference; it's a good number to know.
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")


def cancel_experiment(db: Session, principal: Principal, experiment_id: uuid.UUID) -> None:
    """Queued trials -> cancelled now; running ones get cancel_requested so
    their runner stops them on its next lease renewal."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")
