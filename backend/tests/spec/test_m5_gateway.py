"""Milestone 5: the LLM gateway (non-streaming first)."""
import json
import uuid
from decimal import Decimal

import httpx
import pytest
from fastapi.testclient import TestClient

from src.gateway.app import TrialAccess, create_gateway
from src.gateway.pricing import cost_usd
from src.telemetry.sink import MemorySink

pytestmark = pytest.mark.xfail(raises=NotImplementedError, reason="milestone 5: src/gateway/")

GOOD = "gk_1234abcd_" + "g" * 43
TENANT, TRIAL = uuid.uuid4(), uuid.uuid4()


class FakeResolver:
    def __init__(self, budget=None, spent=Decimal("0")):
        self.access = TrialAccess(TENANT, TRIAL, {"anthropic": "sk-ant-REAL", "openai": "sk-REAL"},
                                  budget, spent)
        self.spend = []

    async def resolve(self, presented_key):
        return self.access if presented_key == GOOD else None

    async def add_spend(self, trial_id, usd, input_tokens, output_tokens):
        self.spend.append((trial_id, input_tokens, output_tokens))


class Upstream:
    """Records what the gateway sent and answers like the provider would."""

    def __init__(self):
        self.requests = []

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        if request.url.path.endswith("/messages"):
            return httpx.Response(200, json={
                "id": "msg_1", "type": "message", "role": "assistant", "model": "claude-x",
                "content": [{"type": "tool_use", "id": "t1", "name": "bash", "input": {"cmd": "ls"}}],
                "stop_reason": "tool_use",
                "usage": {"input_tokens": 120, "output_tokens": 30},
            })
        return httpx.Response(200, json={
            "id": "c1", "object": "chat.completion", "model": "gpt-x",
            "choices": [{"index": 0, "finish_reason": "stop",
                         "message": {"role": "assistant", "content": "hi"}}],
            "usage": {"prompt_tokens": 50, "completion_tokens": 7},
        })


def build(resolver=None):
    upstream = Upstream()
    sink = MemorySink()
    resolver = resolver or FakeResolver()
    client = httpx.AsyncClient(transport=httpx.MockTransport(upstream))
    app = create_gateway(resolver, sink, upstream=client)
    return TestClient(app), upstream, sink, resolver


ANTHROPIC_BODY = {"model": "claude-x", "max_tokens": 100, "messages": [{"role": "user", "content": "hi"}]}


def test_unknown_key_is_401_and_never_forwarded():
    client, upstream, sink, _ = build()
    resp = client.post("/anthropic/v1/messages", json=ANTHROPIC_BODY, headers={"x-api-key": "gk_nope"})
    assert resp.status_code == 401
    assert upstream.requests == [] and sink.llm_calls == []


def test_anthropic_call_swaps_key_and_records_it():
    client, upstream, sink, resolver = build()
    resp = client.post("/anthropic/v1/messages", json=ANTHROPIC_BODY,
                       headers={"x-api-key": GOOD, "anthropic-version": "2023-06-01"})
    assert resp.status_code == 200
    assert resp.json()["usage"]["output_tokens"] == 30

    [sent] = upstream.requests
    assert sent.headers["x-api-key"] == "sk-ant-REAL"
    assert sent.headers["anthropic-version"] == "2023-06-01"
    assert GOOD not in json.dumps(dict(sent.headers))
    assert json.loads(sent.content) == ANTHROPIC_BODY

    [call] = sink.llm_calls
    assert (call.tenant_id, call.trial_id, call.provider, call.model) == (TENANT, TRIAL, "anthropic", "claude-x")
    assert (call.input_tokens, call.output_tokens, call.stop_reason) == (120, 30, "tool_use")
    assert [t["name"] for t in call.tool_calls] == ["bash"]
    assert call.seq == 0 and call.status_code == 200
    assert resolver.spend == [(TRIAL, 120, 30)]


def test_openai_bearer_key():
    client, upstream, sink, _ = build()
    resp = client.post("/openai/v1/chat/completions",
                       json={"model": "gpt-x", "messages": [{"role": "user", "content": "hi"}]},
                       headers={"Authorization": f"Bearer {GOOD}"})
    assert resp.status_code == 200
    [sent] = upstream.requests
    assert sent.headers["authorization"] == "Bearer sk-REAL"
    [call] = sink.llm_calls
    assert (call.input_tokens, call.output_tokens) == (50, 7)


def test_seq_increments_per_trial():
    client, _, sink, _ = build()
    for _ in range(3):
        client.post("/anthropic/v1/messages", json=ANTHROPIC_BODY, headers={"x-api-key": GOOD})
    assert [c.seq for c in sink.llm_calls] == [0, 1, 2]


def test_spent_budget_is_402_without_calling_upstream():
    client, upstream, _, _ = build(FakeResolver(budget=Decimal("1.00"), spent=Decimal("1.00")))
    resp = client.post("/anthropic/v1/messages", json=ANTHROPIC_BODY, headers={"x-api-key": GOOD})
    assert resp.status_code == 402
    assert upstream.requests == []


def test_unknown_model_costs_zero_not_an_error():
    assert cost_usd("anthropic", "never-heard-of-it", 1000, 1000) == Decimal("0")
