"""
Experiment expansion: one ExperimentSpec becomes a list of TrialPlans.

    for task in tasks:            (sorted by id)
      for agent in spec.agents:   (file order)
        for model in agent.models:
          for seed in range(spec.seeds):
            -> TrialPlan

Each plan gets a fingerprint: a hash of everything that decides what the
trial does. Two trials with equal fingerprints are the same experiment cell,
so results can be compared across experiments, cached, or deduplicated.

Milestone 2 in docs/BUILD_GUIDE.md.
"""
from dataclasses import asdict, dataclass, field
from typing import Any, Dict, List, Optional

from src.config.schema import ExperimentSpec, RuntimeSpec, TaskSpec


@dataclass(frozen=True)
class TrialPlan:
    task_id: str
    agent_name: str
    runtime: RuntimeSpec
    model: str
    seed: int
    env: Dict[str, str] = field(default_factory=dict)
    params: Dict[str, Any] = field(default_factory=dict)
    timeout: float = 1800
    image_digest: Optional[str] = None

    def to_json(self) -> Dict[str, Any]:
        data = asdict(self)
        data["runtime"] = self.runtime.model_dump()
        return data


def expand(
    spec: ExperimentSpec,
    tasks: List[TaskSpec],
    runtimes: Dict[str, RuntimeSpec],
) -> List[TrialPlan]:
    """Every trial the experiment asks for, in the deterministic order above.

    - `runtimes` maps name -> RuntimeSpec: the tenant's saved runtimes,
      overridden by the ones declared inline in the spec. An agent naming an
      unknown runtime is a ValueError that names the agent and the runtime.
    - env: runtime.env, then agent.env on top.
    - timeout: the task's own timeout if set, else spec.limits.timeout.
    - Refuse (ValueError) experiments over 100_000 trials; say how many.
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")


def fingerprint(plan: TrialPlan, task: TaskSpec) -> str:
    """Hex sha256 over what determines the trial's behaviour.

    In: task content (prompt, repo, setup, check), runtime image (digest when
    known, else the tag), command, env, model, params, seed, timeout.
    Out: anything that doesn't change behaviour (agent display name,
    experiment name, ids, timestamps).

    It must be stable across processes and Python versions: hash a canonical
    JSON encoding (sorted keys, no whitespace), not repr() or hash().
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")
