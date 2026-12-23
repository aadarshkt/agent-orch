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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
)

// MaxTrials is the most trials one experiment may expand into.
const MaxTrials = 100_000

// ErrInvalid is wrapped by errors that mean the submitted experiment can't
// run as written (the API answers 422).
var ErrInvalid = errors.New("invalid experiment")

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
	resolved := maps.Clone(runtimes)
	if resolved == nil {
		resolved = map[string]config.RuntimeSpec{}
	}
	for _, rt := range spec.Runtimes {
		resolved[rt.Name] = rt
	}

	variants := 0
	for _, agent := range spec.Agents {
		if _, ok := resolved[agent.Runtime]; !ok {
			return nil, fmt.Errorf("%w: agent %q uses runtime %q, which is neither declared in the experiment nor saved for this tenant",
				ErrInvalid, agent.Name, agent.Runtime)
		}
		variants += len(agent.Models)
	}
	// Count before building anything: a typo'd seeds: 10000 must not
	// allocate a million plans just to refuse them.
	total := len(tasks) * variants * spec.Seeds
	if total > MaxTrials {
		return nil, fmt.Errorf("%w: it expands to %d trials (%d tasks x %d agent/model variants x %d seeds); the limit is %d",
			ErrInvalid, total, len(tasks), variants, spec.Seeds, MaxTrials)
	}

	plans := make([]TrialPlan, 0, total)
	for _, task := range tasks {
		timeout := spec.Limits.Timeout
		if task.Timeout != nil {
			timeout = *task.Timeout
		}
		for _, agent := range spec.Agents {
			rt := resolved[agent.Runtime]
			env := map[string]string{}
			maps.Copy(env, rt.Env)
			maps.Copy(env, agent.Env)
			params := map[string]any{}
			maps.Copy(params, agent.Params)
			for _, model := range agent.Models {
				for seed := range spec.Seeds {
					plans = append(plans, TrialPlan{
						TaskID:    task.ID,
						AgentName: agent.Name,
						Runtime:   rt,
						Model:     model,
						Seed:      seed,
						// Each plan gets its own maps: a caller changing one
						// plan must not change its siblings.
						Env:     maps.Clone(env),
						Params:  maps.Clone(params),
						Timeout: timeout,
					})
				}
			}
		}
	}
	return plans, nil
}

// fingerprintInput is what Fingerprint hashes. A struct, not a map, so the
// field set is explicit and its JSON order fixed; encoding/json sorts the
// keys of the maps inside it.
type fingerprintInput struct {
	Prompt  string            `json:"prompt"`
	Repo    *config.Source    `json:"repo"`
	Setup   []string          `json:"setup"`
	Check   []string          `json:"check"`
	Image   string            `json:"image"`
	Command []string          `json:"command"`
	Env     map[string]string `json:"env"`
	Model   string            `json:"model"`
	Params  map[string]any    `json:"params"`
	Seed    int               `json:"seed"`
	Timeout float64           `json:"timeout"`
	// omitempty: tasks without files keep the fingerprints they had.
	Files map[string]string `json:"files,omitempty"`
}

// Fingerprint is the hex SHA-256 of what determines the trial's behaviour.
//
// In: task content (prompt, repo, setup, check, files), runtime image (digest when
// known, else the tag), command, env, model, params, seed, timeout.
// Out: anything that doesn't change behaviour (agent display name,
// experiment name, ids, timestamps).
//
// It hashes canonical JSON: encoding/json sorts map keys and adds no
// whitespace, and nil slices and maps are normalized to empty ones first, so
// "no env" encodes the same whether it arrived as nil or as {}.
func Fingerprint(plan TrialPlan, task config.TaskSpec) string {
	image := plan.Runtime.Image
	if plan.ImageDigest != nil && *plan.ImageDigest != "" {
		image = *plan.ImageDigest
	}
	return HashJSON(fingerprintInput{
		Prompt:  task.Prompt,
		Repo:    task.Repo,
		Setup:   orEmpty(task.Setup),
		Check:   orEmpty(task.Check),
		Image:   image,
		Command: orEmpty(plan.Runtime.Command),
		Env:     orEmptyMap(plan.Env),
		Model:   plan.Model,
		Params:  orEmptyMap(plan.Params),
		Seed:    plan.Seed,
		Timeout: float64(plan.Timeout),
		Files:   task.Files,
	})
}

// HashJSON is the hex SHA-256 of v's JSON encoding. Callers normalize nil
// vs empty themselves; everything else about the encoding is deterministic.
func HashJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		// Only unencodable values (channels, NaN) get here, and none of the
		// hashed types hold them.
		panic(fmt.Sprintf("hash: %v", err))
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func orEmptyMap[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return m
}
