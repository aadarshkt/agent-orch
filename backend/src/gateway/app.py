"""
The LLM gateway: the only way out of a sandbox, and the source of all
agent-level observability.

    sandbox --(gk_ key)--> gateway --(tenant's real key)--> provider
                              |
                              +--> LlmCallRecord (tokens, cost, latency, tool calls)
                              +--> budget check (402 once the trial's budget is spent)

Runs as its own service: `uvicorn src.gateway.app:app --port 8020`. It is
built with create_gateway() so tests can hand it fakes instead of the DB and
the real providers.

Milestone 5 in docs/BUILD_GUIDE.md.
"""
import uuid
from dataclasses import dataclass
from decimal import Decimal
from typing import Optional, Protocol

import httpx
from fastapi import FastAPI

from src.telemetry.sink import TraceSink

UPSTREAMS = {
    "anthropic": "https://api.anthropic.com",
    "openai": "https://api.openai.com/v1",
    "openrouter": "https://openrouter.ai/api/v1",
}


@dataclass(frozen=True)
class TrialAccess:
    """What a valid gateway key unlocks."""
    tenant_id: uuid.UUID
    trial_id: uuid.UUID
    provider_keys: dict          # provider -> real API key (decrypted tenant secret)
    budget_usd: Optional[Decimal]
    spent_usd: Decimal


class KeyResolver(Protocol):
    async def resolve(self, presented_key: str) -> Optional[TrialAccess]:
        """TrialAccess for a live gateway key, else None (unknown, revoked,
        expired, or its trial is no longer running)."""

    async def add_spend(self, trial_id: uuid.UUID, usd: Decimal, input_tokens: int,
                        output_tokens: int) -> None:
        """Add one call's usage to the trial's running totals."""


def create_gateway(resolver: KeyResolver, sink: TraceSink,
                   upstream: Optional[httpx.AsyncClient] = None) -> FastAPI:
    """Build the gateway app.

    Routes (match what SDKs send when their base URL points here):
      POST /anthropic/v1/messages
      POST /openai/v1/chat/completions
      POST /openrouter/api/v1/chat/completions

    Per request:
    1. Read the key from `x-api-key` (Anthropic) or `Authorization: Bearer`
       (OpenAI style). resolve() it; unknown -> 401 in the provider's error
       shape, so the agent's SDK reports it sensibly.
    2. spent >= budget -> 402 without calling upstream.
    3. Forward to UPSTREAMS[provider] with the real key swapped in. Strip the
       gk_ key from every header. Never log the real key.
    4. Streaming (`"stream": true`): pass SSE chunks through as they arrive,
       while accumulating usage from the final chunk. This is the hard part;
       do non-streaming first, get the tests green, then stream.
    5. Emit an LlmCallRecord (seq per trial), call add_spend().
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 5")


def _build_default_app() -> FastAPI:
    """The production wiring (DB-backed resolver, Postgres sink)."""
    app = FastAPI(title="agent-orch gateway")

    @app.get("/health")
    def health():
        return {"ok": True, "ready": False, "detail": "gateway not built yet (BUILD_GUIDE milestone 5)"}

    return app


app = _build_default_app()
