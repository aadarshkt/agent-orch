"""Milestone 1: API keys, secrets, and tenant isolation at the API."""
import uuid
from datetime import datetime, timezone

import pytest
from fastapi.testclient import TestClient
from sqlalchemy import create_engine
from sqlalchemy.orm import sessionmaker
from sqlalchemy.pool import StaticPool

from src.api.main import app
from src.db.models import ApiKey, Base, Experiment, TaskSet, Tenant
from src.db.session import get_db
from src.tenancy.api_keys import generate_key, parse_key, verify_key
from src.tenancy.secrets import SecretBox

pytestmark = pytest.mark.xfail(raises=NotImplementedError, reason="milestone 1 (and 2 for the routes)")


# ── API keys ─────────────────────────────────────────────────────────────


def test_key_format_and_parse():
    key = generate_key("ak")
    kind, prefix, secret = parse_key(key.plaintext)
    assert kind == "ak"
    assert prefix == key.prefix and len(prefix) == 8
    int(prefix, 16)   # hex
    assert len(secret) >= 32
    assert key.plaintext == f"ak_{prefix}_{secret}"


def test_hash_verifies_only_the_right_secret():
    key, other = generate_key("ak"), generate_key("ak")
    assert key.plaintext != other.plaintext and key.prefix != other.prefix
    _, _, secret = parse_key(key.plaintext)
    assert secret not in key.key_hash
    assert verify_key(key.plaintext, key.key_hash)
    assert not verify_key(other.plaintext, key.key_hash)
    assert not verify_key(key.plaintext[:-1] + ("A" if key.plaintext[-1] != "A" else "B"), key.key_hash)


def test_gateway_kind():
    assert parse_key(generate_key("gk").plaintext)[0] == "gk"


@pytest.mark.parametrize("bad", ["", "ak_", "ak_1234abcd", "xx_1234abcd_secret", "ak_zzzzzzzz_secret", "ak_1234abcd_"])
def test_malformed_keys_are_rejected(bad):
    generate_key("ak")   # keeps this test xfail until the module exists
    with pytest.raises(ValueError):
        parse_key(bad)


# ── Secrets ──────────────────────────────────────────────────────────────

MASTER = bytes(range(32))


def test_secret_roundtrip_and_nonce():
    box, tenant = SecretBox(MASTER), uuid.uuid4()
    a, b = box.encrypt(tenant, "sk-live-123"), box.encrypt(tenant, "sk-live-123")
    assert a != b, "same plaintext must not give the same ciphertext"
    assert b"sk-live-123" not in a
    assert box.decrypt(tenant, a) == "sk-live-123"


def test_secret_is_bound_to_its_tenant():
    box = SecretBox(MASTER)
    blob = box.encrypt(uuid.uuid4(), "sk-live-123")
    with pytest.raises(ValueError):
        box.decrypt(uuid.uuid4(), blob)


def test_tampered_secret_fails():
    box, tenant = SecretBox(MASTER), uuid.uuid4()
    blob = bytearray(box.encrypt(tenant, "sk-live-123"))
    blob[-1] ^= 1
    with pytest.raises(ValueError):
        box.decrypt(tenant, bytes(blob))


# ── Isolation at the API ─────────────────────────────────────────────────


@pytest.fixture
def world():
    engine = create_engine("sqlite://", connect_args={"check_same_thread": False}, poolclass=StaticPool)
    Base.metadata.create_all(engine)
    Session = sessionmaker(bind=engine)

    def override():
        db = Session()
        try:
            yield db
        finally:
            db.close()

    app.dependency_overrides[get_db] = override
    yield Session
    app.dependency_overrides.clear()


def _tenant_with_key(db, slug, role="member", revoked=False):
    tenant = Tenant(slug=slug, name=slug)
    db.add(tenant)
    db.flush()
    key = generate_key("ak")
    db.add(ApiKey(tenant_id=tenant.id, name="k", prefix=key.prefix, key_hash=key.key_hash, role=role,
                  revoked_at=datetime.now(timezone.utc) if revoked else None))
    task_set = TaskSet(tenant_id=tenant.id, name="ts", version="v1")
    db.add(task_set)
    db.flush()
    exp = Experiment(tenant_id=tenant.id, name=f"{slug}-exp", spec={}, spec_hash="h", task_set_id=task_set.id)
    db.add(exp)
    db.commit()
    return tenant, key.plaintext, exp.id


def _get(client, path, key=None):
    headers = {"Authorization": f"Bearer {key}"} if key else {}
    resp = client.get(path, headers=headers)
    if resp.status_code == 501:
        raise NotImplementedError(resp.json()["detail"])
    return resp


def test_requests_without_a_valid_key_are_401(world):
    db = world()
    _, _, _ = _tenant_with_key(db, "a")
    _, revoked_key, _ = _tenant_with_key(db, "r", revoked=True)
    gateway_key = generate_key("gk").plaintext
    client = TestClient(app)
    bodies = set()
    for key in (None, "nonsense", "ak_00000000_" + "x" * 43, revoked_key, gateway_key):
        resp = _get(client, "/experiments", key)
        assert resp.status_code == 401, key
        bodies.add(resp.text)
    assert len(bodies) == 1, "every auth failure must look the same"


def test_tenants_never_see_each_other(world):
    db = world()
    _, key_a, exp_a = _tenant_with_key(db, "a")
    _, _, exp_b = _tenant_with_key(db, "b")
    client = TestClient(app)

    listed = {e["id"] for e in _get(client, "/experiments", key_a).json()}
    assert listed == {str(exp_a)}
    assert _get(client, f"/experiments/{exp_a}", key_a).status_code == 200
    assert _get(client, f"/experiments/{exp_b}", key_a).status_code == 404


def test_viewers_cannot_submit(world):
    db = world()
    _, viewer_key, _ = _tenant_with_key(db, "v", role="viewer")
    resp = TestClient(app).post("/experiments", json={"spec": {}, "tasks": []},
                                headers={"Authorization": f"Bearer {viewer_key}"})
    if resp.status_code == 501:
        raise NotImplementedError(resp.json()["detail"])
    assert resp.status_code == 403
