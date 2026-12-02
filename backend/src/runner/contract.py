"""
The black-box harness contract: everything an agent image can rely on.

Any CLI agent (aider, a Claude Code wrapper, a custom loop) runs here if its
entrypoint honours this contract. The platform never parses the agent's
internals; it observes the agent through the gateway (model calls), the
workspace (files before/after), and stdout/stderr (logs).

Inside the sandbox:

    /workspace/repo/            the task repo, checked out at task.repo.ref
    /workspace/task/prompt.md   the task prompt
    /workspace/task/task.json   the full TaskSpec (id, metadata, ...)
    /workspace/out/             anything written here is kept as an artifact

Environment:

    AGENT_*                     the paths above, plus model and params
    ANTHROPIC_BASE_URL          the gateway; every SDK and most CLIs honour
    OPENAI_BASE_URL             these, so model traffic is observable without
    OPENAI_API_BASE             changing the agent
    OPENROUTER_BASE_URL
    ANTHROPIC_API_KEY           all set to the per-trial gateway key (gk_...),
    OPENAI_API_KEY              never to a real provider key: a leaked
    OPENROUTER_API_KEY          sandbox key dies with the trial

Exit code 0 means the agent believes it finished; graders decide whether it
actually succeeded.
"""
from typing import Dict

WORKSPACE = "/workspace"
REPO_DIR = f"{WORKSPACE}/repo"
TASK_DIR = f"{WORKSPACE}/task"
PROMPT_FILE = f"{TASK_DIR}/prompt.md"
TASK_FILE = f"{TASK_DIR}/task.json"
OUT_DIR = f"{WORKSPACE}/out"

PATH_ENV = {
    "AGENT_WORKSPACE": WORKSPACE,
    "AGENT_REPO_DIR": REPO_DIR,
    "AGENT_PROMPT_FILE": PROMPT_FILE,
    "AGENT_TASK_FILE": TASK_FILE,
    "AGENT_OUT_DIR": OUT_DIR,
}

# Provider name -> (base-URL env vars, API-key env vars, gateway path prefix).
PROVIDER_ENV = {
    "anthropic": (["ANTHROPIC_BASE_URL"], ["ANTHROPIC_API_KEY"], "/anthropic"),
    "openai": (["OPENAI_BASE_URL", "OPENAI_API_BASE"], ["OPENAI_API_KEY"], "/openai/v1"),
    "openrouter": (["OPENROUTER_BASE_URL"], ["OPENROUTER_API_KEY"], "/openrouter/api/v1"),
}


def harness_env(
    gateway_url: str,
    gateway_key: str,
    model: str,
    params_json: str,
    runtime_env: Dict[str, str],
) -> Dict[str, str]:
    """The full environment for one trial's sandbox.

    Precedence, lowest first: runtime_env, then PATH_ENV, AGENT_MODEL,
    AGENT_PARAMS_JSON, then every provider base URL and key. Contract
    variables win, so a runtime can't point a provider at somewhere other
    than the gateway or smuggle in a real key under a provider name.

    Milestone 3 in docs/BUILD_GUIDE.md.
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 3")
