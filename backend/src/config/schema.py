"""
Experiment file format.

One YAML file describes one experiment: which tasks, which agents (a black-box
CLI harness plus a model), how many seeds, the budget, and how to grade.

    version: 1
    name: swe-lite-localization
    tasks: {source: dir, path: ./tasks, limit: 50}
    agents:
      - name: aider
        runtime: aider
        models: [claude-sonnet-5-5, gpt-x]
    seeds: 3
    budget: {per_trial_usd: 2, total_usd: 300}
    limits: {timeout: 30m, max_concurrency: 50}
    graders:
      - {type: command, name: tests_pass, command: ["bash", "-lc", "pytest -q"]}

`agents × models × tasks × seeds` expands into trials; see
src/experiments/expand.py. Everything here is validated before anything is
queued, so a typo fails at `orch validate`, not an hour into a run.
"""
import re
from typing import Any, Dict, List, Literal, Optional

from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator

_DURATION = re.compile(r"^\s*(\d+(?:\.\d+)?)\s*(ms|s|m|h)?\s*$")
_UNIT_SECONDS = {"ms": 0.001, "s": 1, "m": 60, "h": 3600, None: 1}


def parse_duration(value: Any) -> float:
    """Seconds from a number or a string like "90", "45s", "30m", "2h"."""
    if isinstance(value, (int, float)) and not isinstance(value, bool):
        seconds = float(value)
    else:
        match = _DURATION.match(str(value))
        if not match:
            raise ValueError(f"not a duration: {value!r} (use e.g. 90, 45s, 30m, 2h)")
        seconds = float(match.group(1)) * _UNIT_SECONDS[match.group(2)]
    if seconds <= 0:
        raise ValueError(f"duration must be positive: {value!r}")
    return seconds


class Strict(BaseModel):
    # Unknown keys are errors: a misspelled `budjet:` must not silently vanish.
    model_config = ConfigDict(extra="forbid")


class Source(Strict):
    """A git repo checked out at an explicit ref, optionally narrowed to a path."""
    repo: str
    ref: str
    path: str = ""


class RuntimeSpec(Strict):
    """A black-box agent harness: an image whose entrypoint runs the agent.

    The harness reads its task from the paths in src/runner/contract.py and
    talks to models only through the gateway base URLs it is handed.
    """
    name: str
    image: str
    command: List[str] = Field(default_factory=list)
    env: Dict[str, str] = Field(default_factory=dict)
    # Tenant secrets (by name) the harness needs besides model access,
    # e.g. a GitHub token for private repos. Model keys are never listed here:
    # the sandbox only ever gets a per-trial gateway key.
    secrets: List[str] = Field(default_factory=list)
    cpus: Optional[float] = None
    memory: Optional[str] = None
    platform: Optional[str] = None


class TaskSpec(Strict):
    """One unit of work. `check` is what the command grader runs afterwards."""
    id: str
    prompt: str
    repo: Optional[Source] = None
    setup: List[str] = Field(default_factory=list)
    check: List[str] = Field(default_factory=list)
    timeout: Optional[float] = None
    metadata: Dict[str, Any] = Field(default_factory=dict)

    @field_validator("id")
    @classmethod
    def _safe_id(cls, value: str) -> str:
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", value):
            raise ValueError("task id must be 1-128 chars of [A-Za-z0-9_.-]")
        return value

    @field_validator("timeout", mode="before")
    @classmethod
    def _duration(cls, value):
        return None if value is None else parse_duration(value)


class TaskSource(Strict):
    """Where the tasks come from.

    - dir:    `path/<task>/task.yaml` (+ optional `prompt.md` next to it)
    - jsonl:  one TaskSpec object per line
    - inline: the `items` list right here
    """
    source: Literal["dir", "jsonl", "inline"] = "dir"
    path: Optional[str] = None
    items: List[TaskSpec] = Field(default_factory=list)
    limit: Optional[int] = Field(default=None, ge=1)
    include: List[str] = Field(default_factory=list)   # task id globs

    @model_validator(mode="after")
    def _needs_location(self):
        if self.source == "inline" and not self.items:
            raise ValueError("inline task source needs `items`")
        if self.source != "inline" and not self.path:
            raise ValueError(f"{self.source} task source needs `path`")
        return self


class AgentSpec(Strict):
    """A harness plus the models to try it with. Each model is its own variant."""
    name: str
    runtime: str
    models: List[str] = Field(min_length=1)
    env: Dict[str, str] = Field(default_factory=dict)
    # Free-form knobs passed to the harness as AGENT_PARAMS_JSON, e.g. temperature.
    params: Dict[str, Any] = Field(default_factory=dict)

    @model_validator(mode="before")
    @classmethod
    def _model_alias(cls, data):
        # `model: x` reads better than `models: [x]` for the common case.
        if isinstance(data, dict) and "model" in data:
            data = dict(data)
            model = data.pop("model")
            data.setdefault("models", model if isinstance(model, list) else [model])
        return data


class Budget(Strict):
    per_trial_usd: Optional[float] = Field(default=None, gt=0)
    total_usd: Optional[float] = Field(default=None, gt=0)


class Limits(Strict):
    timeout: float = 1800
    max_concurrency: Optional[int] = Field(default=None, ge=1)
    # Glob on model name -> max concurrent trials using it (rate-limit guard).
    per_model: Dict[str, int] = Field(default_factory=dict)
    max_attempts: int = Field(default=3, ge=1)   # infra failures only

    @field_validator("timeout", mode="before")
    @classmethod
    def _duration(cls, value):
        return parse_duration(value)


class SandboxPolicy(Strict):
    # gateway-only: the sandbox can reach the LLM gateway and nothing else.
    # allowlist: gateway plus `egress_allow` hosts (package registries, etc).
    network: Literal["gateway-only", "allowlist", "none"] = "gateway-only"
    egress_allow: List[str] = Field(default_factory=list)
    # OCI runtime; runsc (gVisor) is required for multi-tenant hosts.
    oci_runtime: Optional[str] = None


class GraderSpec(Strict):
    type: Literal["command"]
    name: str
    # Overrides the task's own `check` when set.
    command: List[str] = Field(default_factory=list)
    timeout: float = 600

    @field_validator("timeout", mode="before")
    @classmethod
    def _duration(cls, value):
        return parse_duration(value)


class ExperimentSpec(Strict):
    version: Literal[1] = 1
    name: str
    description: Optional[str] = None
    tasks: TaskSource
    agents: List[AgentSpec] = Field(min_length=1)
    runtimes: List[RuntimeSpec] = Field(default_factory=list)
    seeds: int = Field(default=1, ge=1, le=100)
    budget: Budget = Field(default_factory=Budget)
    limits: Limits = Field(default_factory=Limits)
    sandbox: SandboxPolicy = Field(default_factory=SandboxPolicy)
    graders: List[GraderSpec] = Field(default_factory=list)

    @model_validator(mode="after")
    def _unique_names(self):
        for label, names in (
            ("agent", [a.name for a in self.agents]),
            ("runtime", [r.name for r in self.runtimes]),
            ("grader", [g.name for g in self.graders]),
        ):
            dupes = sorted({n for n in names if names.count(n) > 1})
            if dupes:
                raise ValueError(f"duplicate {label} names: {', '.join(dupes)}")
        return self
