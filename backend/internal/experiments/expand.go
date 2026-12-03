// Package experiments turns a submitted experiment into stored, queued
// trials.
//
// Expansion: one ExperimentSpec becomes a list of TrialPlans.
//
//	for task in tasks:            (sorted by id)
//	  for agent in spec.Agents:   (file order)
//	    for model in agent.Models:
//	      for seed in 0..spec.Seeds-1:
//	        -> TrialPlan
//
// Each plan gets a fingerprint: a hash of everything that decides what the
// trial does. Two trials with equal fingerprints are the same experiment
// cell, so results can be compared across experiments, cached, or
// deduplicated.
//
// BUILD_GUIDE step 2.
package experiments

import (
	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// MaxTrials is the most trials one experiment may expand into.
const MaxTrials = 100_000

// TrialPlan is everything a runner needs to run one trial. It is stored as
// the trial's plan (JSONB), so its JSON names are part of the schema.
type TrialPlan struct {
	TaskID      string             `json:"task_id"`
	AgentName   string             `json:"agent_name"`
	Runtime     config.RuntimeSpec `json:"runtime"`
	Model       string             `json:"model"`
	Seed        int                `json:"seed"`
	Env         map[string]string  `json:"env"`
	Params      map[string]any     `json:"params"`
	Timeout     config.Seconds     `json:"timeout"`
	ImageDigest *string            `json:"image_digest"`
}

// Expand returns every trial the experiment asks for, in the deterministic
// order above.
//
//   - runtimes maps name -> RuntimeSpec: the tenant's saved runtimes,
//     overridden by the ones declared inline in the spec. An agent naming an
//     unknown runtime is an error that names the agent and the runtime.
//   - Env: runtime.Env, then agent.Env on top.
//   - Timeout: the task's own timeout if set, else spec.Limits.Timeout.
//   - Refuse experiments over MaxTrials; say how many trials it asked for.
func Expand(spec *config.ExperimentSpec, tasks []config.TaskSpec, runtimes map[string]config.RuntimeSpec) ([]TrialPlan, error) {
	return nil, todo.Step(2)
}

// Fingerprint is the hex SHA-256 of what determines the trial's behaviour.
//
// In: task content (prompt, repo, setup, check), runtime image (digest when
// known, else the tag), command, env, model, params, seed, timeout.
// Out: anything that doesn't change behaviour (agent display name,
// experiment name, ids, timestamps).
//
// It must be stable across processes, machines and Go versions: hash a
// canonical JSON encoding. encoding/json sorts map keys and adds no
// whitespace, which gets you most of the way; think about what else could
// make two equal plans encode differently (a nil vs an empty map, say).
func Fingerprint(plan TrialPlan, task config.TaskSpec) string {
	panic(todo.Step(2))
}
