"""Milestone 2: experiment expansion and fingerprints."""
import dataclasses
import re

import pytest

from src.config.loader import parse_experiment
from src.config.schema import RuntimeSpec, TaskSpec
from src.experiments.expand import expand, fingerprint

pytestmark = pytest.mark.xfail(raises=NotImplementedError, reason="milestone 2: src/experiments/expand.py")

TASKS = [TaskSpec(id="b", prompt="second"), TaskSpec(id="a", prompt="first", timeout=60)]
SAVED = {"aider": RuntimeSpec(name="aider", image="aider:1", env={"A": "runtime", "B": "runtime"})}


def spec(**overrides):
    data = {
        "name": "exp",
        "tasks": {"source": "inline", "items": [{"id": "x", "prompt": "unused"}]},
        "agents": [
            {"name": "one", "runtime": "aider", "models": ["m1", "m2"], "env": {"B": "agent"}},
            {"name": "two", "runtime": "aider", "models": ["m3"]},
        ],
        "seeds": 2,
        "limits": {"timeout": "10m"},
    }
    data.update(overrides)
    return parse_experiment(data)


def test_matrix_size_and_order():
    plans = expand(spec(), sorted(TASKS, key=lambda t: t.id), SAVED)
    assert len(plans) == 2 * (2 + 1) * 2
    assert [(p.task_id, p.agent_name, p.model, p.seed) for p in plans[:6]] == [
        ("a", "one", "m1", 0), ("a", "one", "m1", 1),
        ("a", "one", "m2", 0), ("a", "one", "m2", 1),
        ("a", "two", "m3", 0), ("a", "two", "m3", 1),
    ]


def test_env_and_timeout_precedence():
    plans = expand(spec(), sorted(TASKS, key=lambda t: t.id), SAVED)
    first = plans[0]
    assert first.env == {"A": "runtime", "B": "agent"}
    assert first.timeout == 60                      # task "a" sets its own
    assert plans[-1].timeout == 600                 # task "b" falls back to limits


def test_inline_runtime_overrides_saved():
    s = spec(runtimes=[{"name": "aider", "image": "aider:2"}])
    plans = expand(s, TASKS, SAVED)
    assert {p.runtime.image for p in plans} == {"aider:2"}


def test_unknown_runtime_names_agent_and_runtime():
    s = spec(agents=[{"name": "ghost-agent", "runtime": "nope", "models": ["m"]}])
    with pytest.raises(ValueError, match=r"ghost-agent.*nope|nope.*ghost-agent"):
        expand(s, TASKS, SAVED)


def test_refuses_absurd_experiments():
    s = spec(seeds=100, agents=[{"name": "a", "runtime": "aider", "models": [f"m{i}" for i in range(50)]}])
    many = [TaskSpec(id=f"t{i}", prompt="p") for i in range(25)]   # 25*50*100 = 125k
    with pytest.raises(ValueError, match="125000|125,000"):
        expand(s, many, SAVED)


def test_fingerprint_is_stable_and_sensitive():
    plans = expand(spec(), sorted(TASKS, key=lambda t: t.id), SAVED)
    task_a = sorted(TASKS, key=lambda t: t.id)[0]
    base = plans[0]
    fp = fingerprint(base, task_a)
    assert re.fullmatch(r"[0-9a-f]{64}", fp)
    assert fingerprint(dataclasses.replace(base), task_a) == fp

    renamed = dataclasses.replace(base, agent_name="renamed")
    assert fingerprint(renamed, task_a) == fp, "display names don't change behaviour"

    for changed in (
        dataclasses.replace(base, model="other"),
        dataclasses.replace(base, seed=99),
        dataclasses.replace(base, image_digest="sha256:abc"),
        dataclasses.replace(base, env={**base.env, "X": "1"}),
    ):
        assert fingerprint(changed, task_a) != fp
    assert fingerprint(base, task_a.model_copy(update={"prompt": "different"})) != fp
