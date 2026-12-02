"""Milestone 4: leases on Postgres.

Needs a disposable database (its tables are dropped and recreated):

    docker run -d --name orch-test-pg -e POSTGRES_PASSWORD=pg -p 5434:5432 postgres:16
    export TEST_DATABASE_URL=postgresql+psycopg://postgres:pg@localhost:5434/postgres
"""
import os
import threading
from datetime import datetime, timedelta, timezone

import pytest
from sqlalchemy import create_engine, select
from sqlalchemy.orm import sessionmaker

from src.db.models import Base, Experiment, Task, TaskSet, Tenant, Trial
from src.runner.lease import Outcome, claim, complete, reap_expired, renew

URL = os.getenv("TEST_DATABASE_URL")
pytestmark = [
    pytest.mark.postgres,
    pytest.mark.skipif(not URL, reason="TEST_DATABASE_URL not set"),
    pytest.mark.xfail(raises=NotImplementedError, reason="milestone 4: src/runner/lease.py"),
]

NOW = datetime(2026, 12, 1, 12, 0, tzinfo=timezone.utc)


@pytest.fixture
def Session():
    engine = create_engine(URL)
    Base.metadata.drop_all(engine)
    Base.metadata.create_all(engine)
    yield sessionmaker(bind=engine, expire_on_commit=False)
    engine.dispose()


def make_tenant(db, slug, max_concurrent=50):
    tenant = Tenant(slug=slug, name=slug, max_concurrent_trials=max_concurrent)
    db.add(tenant)
    db.flush()
    task_set = TaskSet(tenant_id=tenant.id, name="ts", version="v")
    db.add(task_set)
    db.flush()
    task = Task(tenant_id=tenant.id, task_set_id=task_set.id, external_id="t", spec={}, spec_hash="h")
    exp = Experiment(tenant_id=tenant.id, name="e", spec={}, spec_hash="h", task_set_id=task_set.id)
    db.add_all([task, exp])
    db.flush()
    return tenant, exp, task


def queue(db, tenant, exp, task, n, priority=0, start=NOW - timedelta(hours=1)):
    trials = [
        Trial(tenant_id=tenant.id, experiment_id=exp.id, task_id=task.id, agent_name="a",
              runtime_name="r", model="m", seed=i, fingerprint=f"{i}", plan={},
              priority=priority, queued_at=start + timedelta(seconds=i))
        for i in range(n)
    ]
    db.add_all(trials)
    db.commit()
    return trials


def test_claim_sets_lease_fields(Session):
    with Session() as db:
        queue(db, *make_tenant(db, "a"), 5)
        got = claim(db, "runner-1", 3, NOW)
        db.commit()
    assert len(got) == 3
    for t in got:
        assert (t.status, t.lease_owner, t.attempts) == ("leased", "runner-1", 1)
        assert t.lease_expires_at > NOW


def test_concurrent_claims_never_overlap(Session):
    with Session() as db:
        queue(db, *make_tenant(db, "a", max_concurrent=1000), 200)
    results = {}

    def worker(name):
        with Session() as db:
            ids = []
            for _ in range(20):
                ids += [t.id for t in claim(db, name, 5, NOW)]
                db.commit()
            results[name] = ids

    threads = [threading.Thread(target=worker, args=(f"r{i}",)) for i in range(4)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    all_ids = [i for ids in results.values() for i in ids]
    assert len(all_ids) == len(set(all_ids)) == 200


def test_tenant_concurrency_cap(Session):
    with Session() as db:
        queue(db, *make_tenant(db, "a", max_concurrent=3), 10)
        assert len(claim(db, "r1", 10, NOW)) == 3
        db.commit()
        assert claim(db, "r2", 10, NOW) == []


def test_fair_across_tenants(Session):
    with Session() as db:
        queue(db, *make_tenant(db, "big"), 100, start=NOW - timedelta(days=1))
        small, exp, task = make_tenant(db, "small")
        queue(db, small, exp, task, 1)
        got = claim(db, "r1", 2, NOW)
    assert small.id in {t.tenant_id for t in got}


def test_priority_then_age(Session):
    with Session() as db:
        tenant, exp, task = make_tenant(db, "a")
        old = queue(db, tenant, exp, task, 2)
        urgent = queue(db, tenant, exp, task, 1, priority=10, start=NOW)
        got = claim(db, "r1", 2, NOW)
    assert [t.id for t in got] == [urgent[0].id, old[0].id]


def test_renew_reports_lost_and_cancelled(Session):
    with Session() as db:
        queue(db, *make_tenant(db, "a"), 3)
        a, b, c = claim(db, "r1", 3, NOW)
        db.commit()
        b.cancel_requested = True
        c.lease_owner = "someone-else"
        db.commit()
        lost = renew(db, "r1", [a.id, b.id, c.id], NOW)
    assert set(lost) == {b.id, c.id}


def test_late_completion_from_a_zombie_is_dropped(Session):
    with Session() as db:
        queue(db, *make_tenant(db, "a"), 1)
        [t] = claim(db, "r1", 1, NOW)
        db.commit()
        assert reap_expired(db, NOW + timedelta(hours=1)) == 1
        db.commit()
        [t2] = claim(db, "r2", 1, NOW + timedelta(hours=1))
        db.commit()
        assert not complete(db, "r1", t.id, Outcome("succeeded"), NOW + timedelta(hours=1))
        assert complete(db, "r2", t2.id, Outcome("failed", "agent"), NOW + timedelta(hours=1))
        db.commit()
        final = db.scalar(select(Trial).where(Trial.id == t.id))
    assert (final.status, final.failure_kind, final.attempts) == ("failed", "agent", 2)


def test_reaper_gives_up_after_max_attempts(Session):
    with Session() as db:
        tenant, exp, task = make_tenant(db, "a")
        [trial] = queue(db, tenant, exp, task, 1)
        trial.max_attempts = 2
        db.commit()
        t = NOW
        for _ in range(2):
            assert claim(db, "r1", 1, t)
            db.commit()
            t += timedelta(hours=1)
            reap_expired(db, t)
            db.commit()
        final = db.get(Trial, trial.id)
        db.refresh(final)
    assert (final.status, final.failure_kind) == ("failed", "infra")

