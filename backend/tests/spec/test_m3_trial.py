"""Milestone 3: one trial end to end, safely: contract env, sandbox policy,
failure classification."""
import json
import os
import shutil
import tempfile

import pytest

from src.runner.contract import PATH_ENV, harness_env
from src.runner.outcome import classify
from src.sandbox.base import SandboxError
from src.sandbox.docker_sandbox import DockerSandboxProvider

GATEWAY = "http://gateway:8020"
KEY = "gk_1234abcd_" + "s" * 43

not_built = pytest.mark.xfail(raises=NotImplementedError, reason="milestone 3")


# ── harness_env ──────────────────────────────────────────────────────────


@not_built
def test_env_points_every_provider_at_the_gateway():
    env = harness_env(GATEWAY, KEY, "claude-x", '{"t": 0}', {})
    for var in ("ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY"):
        assert env[var] == KEY
    assert env["ANTHROPIC_BASE_URL"] == f"{GATEWAY}/anthropic"
    assert env["OPENAI_BASE_URL"] == env["OPENAI_API_BASE"] == f"{GATEWAY}/openai/v1"
    assert env["OPENROUTER_BASE_URL"] == f"{GATEWAY}/openrouter/api/v1"
    assert env["AGENT_MODEL"] == "claude-x"
    assert json.loads(env["AGENT_PARAMS_JSON"]) == {"t": 0}
    for name, value in PATH_ENV.items():
        assert env[name] == value


@not_built
def test_runtime_env_cannot_override_the_contract():
    sneaky = {
        "ANTHROPIC_API_KEY": "sk-ant-real",
        "OPENAI_BASE_URL": "https://api.openai.com/v1",
        "AGENT_OUT_DIR": "/etc",
        "HARMLESS": "kept",
    }
    env = harness_env(GATEWAY, KEY, "m", "{}", sneaky)
    assert env["ANTHROPIC_API_KEY"] == KEY
    assert env["OPENAI_BASE_URL"].startswith(GATEWAY)
    assert env["AGENT_OUT_DIR"] == PATH_ENV["AGENT_OUT_DIR"]
    assert env["HARMLESS"] == "kept"


# ── classify ─────────────────────────────────────────────────────────────


@not_built
@pytest.mark.parametrize("kwargs, status, kind", [
    (dict(exit_code=0), "succeeded", None),
    (dict(exit_code=1), "failed", "agent"),
    (dict(exit_code=125), "failed", "infra"),
    (dict(exit_code=127), "failed", "infra"),
    (dict(exit_code=None, sandbox_error="pull failed"), "failed", "infra"),
    (dict(exit_code=None, timed_out=True), "failed", "timeout"),
    (dict(exit_code=None, timed_out=True, budget_exceeded=True), "failed", "budget"),
    (dict(exit_code=137, oom_killed=True), "failed", "agent"),
])
def test_failures_are_attributed(kwargs, status, kind):
    outcome = classify(**kwargs)
    assert (outcome.status, outcome.failure_kind) == (status, kind)
    if kwargs.get("oom_killed"):
        assert "memory" in (outcome.error or "").lower()


# ── sandbox policy (these fail by assertion, not NotImplementedError) ────

policy = pytest.mark.xfail(reason="milestone 3: apply network/runtime/labels in DockerSandbox.run_args")


@pytest.fixture
def tmp():
    path = tempfile.mkdtemp()
    yield path
    shutil.rmtree(path, ignore_errors=True)


def _args(tmp, **kwargs):
    sandbox = DockerSandboxProvider().create(workspace=os.path.join(tmp, "ws"), image="img:1", **kwargs)
    return sandbox.run_args(["run.sh"])


def _pairs(args):
    return list(zip(args, args[1:]))


@policy
def test_no_network_by_default(tmp):
    assert ("--network", "none") in _pairs(_args(tmp))


@policy
def test_named_network(tmp):
    pairs = _pairs(_args(tmp, network="trial-egress"))
    assert ("--network", "trial-egress") in pairs and ("--network", "none") not in pairs


@policy
def test_oci_runtime_and_labels(tmp):
    pairs = _pairs(_args(tmp, oci_runtime="runsc", labels={"agent-orch.runner": "r1"}))
    assert ("--runtime", "runsc") in pairs
    assert ("--label", "agent-orch.runner=r1") in pairs


@policy
def test_env_file_inside_workspace_is_refused(tmp):
    ws = os.path.join(tmp, "ws")
    with pytest.raises(SandboxError):
        DockerSandboxProvider().create(workspace=ws, image="img:1", env_file=os.path.join(ws, ".env"))
