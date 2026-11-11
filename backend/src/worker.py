"""
Worker daemon — executes queued workflow runs outside the API process.

The API only writes a `workflow_jobs` row; this process claims pending rows
and runs them. Claiming uses SELECT ... FOR UPDATE SKIP LOCKED, so any number
of workers can poll the same table without two of them taking the same job.

A job is either a fresh run or the resume of a run that a reviewer approved.
The worker tells them apart by whether the thread already has a checkpoint:
the review endpoint records the verdict there before putting the job back to
`pending`.

Run with:
    PYTHONPATH=. python -m src.worker

SIGINT/SIGTERM stop the worker after the job in hand finishes. A second signal
exits at once, leaving that job `running`.
"""
import os
import signal
import sys
import threading
from datetime import datetime
from pathlib import Path
from typing import Optional

from src.db import session as db_session
from src.db.models import WorkflowExecutionModel, WorkflowJobModel

POLL_INTERVAL_SECONDS = float(os.getenv("WORKER_POLL_INTERVAL", "1.0"))


def claim_job(db) -> Optional[WorkflowJobModel]:
    """Take the oldest pending job, or return None if there is none.

    The row lock is held only until the commit that marks the job `running`;
    from then on the status itself keeps other workers away.
    """
    job = (
        db.query(WorkflowJobModel)
        .filter_by(status="pending")
        .order_by(WorkflowJobModel.created_at)
        .with_for_update(skip_locked=True)
        .first()
    )
    if job is None:
        db.rollback()
        return None
    job.status = "running"
    job.started_at = datetime.utcnow()
    job.completed_at = None
    job.error = None
    job.attempts = (job.attempts or 0) + 1
    db.commit()
    return job


def has_checkpoint(checkpointer, thread_id: str) -> bool:
    return checkpointer.get_tuple({"configurable": {"thread_id": thread_id}}) is not None


def execute_job(db, job: WorkflowJobModel, checkpointer) -> None:
    """Run a claimed job to its next stopping point and record the outcome.

    `run_workflow_sync` records step failures on the execution row rather than
    raising, so the job's outcome is read back from there. A run that stops at
    an approval gate leaves its job `paused` until a reviewer re-queues it.
    """
    from src.api.routes.workflows import run_workflow_sync

    try:
        run_workflow_sync(
            job.thread_id,
            job.workflow_id,
            checkpointer,
            loop=None,
            is_resume=has_checkpoint(checkpointer, job.thread_id),
            inputs=job.inputs,
        )
        db.expire_all()
        execution = (
            db.query(WorkflowExecutionModel).filter_by(thread_id=job.thread_id).first()
        )
        outcome = execution.status if execution else "completed"
        if outcome == "paused":
            job.status = "paused"
        elif outcome == "failed":
            job.status = "failed"
            job.error = execution.error
            job.completed_at = datetime.utcnow()
        else:
            job.status = "completed"
            job.completed_at = datetime.utcnow()
    except Exception as e:
        db.rollback()
        job.status = "failed"
        job.error = str(e)
        job.completed_at = datetime.utcnow()
    db.commit()


class Worker:
    def __init__(self, checkpointer, poll_interval: float = POLL_INTERVAL_SECONDS):
        self.checkpointer = checkpointer
        self.poll_interval = poll_interval
        self._stop = threading.Event()

    def run_once(self) -> bool:
        """Claim and execute at most one job; returns whether one ran."""
        # Looked up per call so tests can point the module at their own database.
        db = db_session.SessionLocal()
        try:
            job = claim_job(db)
            if job is None:
                return False
            print(f"[worker] Running job {job.id} (thread {job.thread_id}, attempt {job.attempts})")
            execute_job(db, job, self.checkpointer)
            print(f"[worker] Job {job.id} finished: {job.status}")
            return True
        finally:
            db.close()

    def run_forever(self) -> None:
        print(f"[worker] Polling for jobs every {self.poll_interval}s")
        while not self._stop.is_set():
            try:
                ran = self.run_once()
            except Exception as e:
                # A database blip must not kill the daemon; back off and retry.
                print(f"[worker] Poll failed: {e}")
                ran = False
            if not ran:
                self._stop.wait(self.poll_interval)
        print("[worker] Stopped.")

    def stop(self) -> None:
        self._stop.set()

    def install_signal_handlers(self) -> None:
        def handle(signum, _frame):
            if self._stop.is_set():
                print("[worker] Second signal, exiting now.")
                sys.exit(1)
            print(f"[worker] Received {signal.Signals(signum).name}, finishing current job...")
            self.stop()

        signal.signal(signal.SIGINT, handle)
        signal.signal(signal.SIGTERM, handle)


def main() -> None:
    import src.executors  # noqa: F401  (registers executors)
    from src.config.parser import load_runtimes
    from src.engine.checkpointer import get_checkpointer
    from src.registry.runtime_registry import register_runtimes

    config_dir = Path(__file__).resolve().parent.parent / "config"
    runtimes_path = os.getenv("RUNTIMES_CONFIG", str(config_dir / "runtimes.yaml"))
    register_runtimes(load_runtimes(runtimes_path))
    print(f"[worker] Loaded runtimes from {runtimes_path}")

    # The API reads the checkpoints this process writes, so an in-memory
    # fallback would silently lose every run. Without Postgres, don't start.
    with get_checkpointer() as checkpointer:
        worker = Worker(checkpointer)
        worker.install_signal_handlers()
        worker.run_forever()


if __name__ == "__main__":
    main()
