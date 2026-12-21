// Package runner is the data plane: the harness contract, leases, failure
// classification, and the runner process that runs trials in sandboxes.
package runner

// The black-box harness contract: everything an agent image can rely on.
//
// Any CLI agent (aider, a Claude Code wrapper, a custom loop) runs here if
// its entrypoint honours this contract. The platform never parses the
// agent's internals; it observes the agent through the gateway (model
// calls), the workspace (files before/after), and stdout/stderr (logs).
//
// Inside the sandbox:
//
//	/workspace/repo/            the task repo, checked out at task.repo.ref
//	/workspace/task/prompt.md   the task prompt
//	/workspace/task/task.json   the full TaskSpec (id, metadata, ...)
//	/workspace/out/             anything written here is kept as an artifact
//	/workspace/.harness/        the same, for the harness's own files (its
//	                            transcript), out of the agent's way
//
// Environment:
//
//	AGENT_*                     the paths above, plus model and params
//	ANTHROPIC_BASE_URL          the gateway; every SDK and most CLIs honour
//	OPENAI_BASE_URL             these, so model traffic is observable without
//	OPENAI_API_BASE             changing the agent
//	OPENROUTER_BASE_URL
//	OPENCODE_BASE_URL           the gateway's OpenCode Zen prefix; a harness
//	                            appends /inference/openai/v1 (opencode config)
//	COMMANDCODE_API_URL         the gateway's Command Code prefix; the CLI
//	                            honours it with COMMANDCODE_SANDBOX=true
//	ANTHROPIC_API_KEY           all set to the per-trial gateway key (gk_...),
//	OPENAI_API_KEY              never to a real provider key: a leaked
//	OPENROUTER_API_KEY          sandbox key dies with the trial
//	OPENCODE_API_KEY
//	COMMAND_CODE_API_KEY
//
// Exit code 0 means the agent believes it finished; graders decide whether
// it actually succeeded.
//
// Swarm trials (internal/swarm) add two outputs, and SWARM_PHASE says which
// applies: discovery writes out/findings.json, verification writes
// out/poc/run.sh (exit 0 only if the vulnerability triggers). Task files,
// such as a replayed PoC, are staged under /workspace/task/files/.

import "strings"

const (
	Workspace  = "/workspace"
	RepoDir    = Workspace + "/repo"
	TaskDir    = Workspace + "/task"
	PromptFile = TaskDir + "/prompt.md"
	TaskFile   = TaskDir + "/task.json"
	OutDir     = Workspace + "/out"
)

// PathEnv is the contract's path variables.
var PathEnv = map[string]string{
	"AGENT_WORKSPACE":   Workspace,
	"AGENT_REPO_DIR":    RepoDir,
	"AGENT_PROMPT_FILE": PromptFile,
	"AGENT_TASK_FILE":   TaskFile,
	"AGENT_OUT_DIR":     OutDir,
}

// ProviderEnv says, per provider, which variables carry the base URL and the
// key, and the gateway path prefix the base URL points at.
type ProviderEnv struct {
	BaseURLVars []string
	KeyVars     []string
	GatewayPath string
}

var Providers = map[string]ProviderEnv{
	"anthropic":  {[]string{"ANTHROPIC_BASE_URL"}, []string{"ANTHROPIC_API_KEY"}, "/anthropic"},
	"openai":     {[]string{"OPENAI_BASE_URL", "OPENAI_API_BASE"}, []string{"OPENAI_API_KEY"}, "/openai/v1"},
	"openrouter": {[]string{"OPENROUTER_BASE_URL"}, []string{"OPENROUTER_API_KEY"}, "/openrouter/api/v1"},
	// Not standard SDK variables: the opencode and Command Code harnesses
	// (docker/opencode-agent, docker/commandcode-agent) read these.
	"opencode":    {[]string{"OPENCODE_BASE_URL"}, []string{"OPENCODE_API_KEY"}, "/opencode"},
	"commandcode": {[]string{"COMMANDCODE_API_URL"}, []string{"COMMAND_CODE_API_KEY"}, "/commandcode"},
}

// HarnessEnv is the full environment for one trial's sandbox.
//
// Precedence, lowest first: runtimeEnv, then PathEnv, AGENT_MODEL,
// AGENT_PARAMS_JSON, then every provider base URL and key. Contract
// variables win, so a runtime can't point a provider at somewhere other than
// the gateway or smuggle in a real key under a provider name.
//
// BUILD_GUIDE step 3.
func HarnessEnv(gatewayURL, gatewayKey, model, paramsJSON string, runtimeEnv map[string]string) map[string]string {
	env := make(map[string]string, len(runtimeEnv)+len(PathEnv)+10)
	for k, v := range runtimeEnv {
		env[k] = v
	}
	for k, v := range PathEnv {
		env[k] = v
	}
	env["AGENT_MODEL"] = model
	if paramsJSON == "" {
		paramsJSON = "{}"
	}
	env["AGENT_PARAMS_JSON"] = paramsJSON
	base := strings.TrimRight(gatewayURL, "/")
	for _, p := range Providers {
		for _, name := range p.BaseURLVars {
			env[name] = base + p.GatewayPath
		}
		for _, name := range p.KeyVars {
			env[name] = gatewayKey
		}
	}
	return env
}
