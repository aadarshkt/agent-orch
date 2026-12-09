package api

// API request and response shapes. The frontend (frontend/src/lib/api.ts)
// and the orch CLI mirror these JSON names.

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// SubmitExperimentRequest is the experiment YAML plus its tasks, already
// loaded by the CLI. The CLI reads task files locally (they may live in the
// user's repo), so the API never touches the client's filesystem. Rebuild
// them with config.ParseExperiment and config.ParseTask.
type SubmitExperimentRequest struct {
	Spec  map[string]any   `json:"spec"`
	Tasks []map[string]any `json:"tasks"`
}

type StatusCounts struct {
	Queued    int `json:"queued"`
	Leased    int `json:"leased"`
	Running   int `json:"running"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Cancelled int `json:"cancelled"`
}

type ExperimentOut struct {
	ID         uuid.UUID    `json:"id"`
	Name       string       `json:"name"`
	Status     string       `json:"status"`
	CreatedAt  time.Time    `json:"created_at"`
	FinishedAt *time.Time   `json:"finished_at"`
	Counts     StatusCounts `json:"counts"`
	CostUSD    float64      `json:"cost_usd"`
}

// MatrixCell is the results for one (agent, model) on one task, aggregated
// over seeds.
type MatrixCell struct {
	Task        string      `json:"task"`
	Agent       string      `json:"agent"`
	Model       string      `json:"model"`
	Trials      int         `json:"trials"`
	Passed      int         `json:"passed"`
	InfraFailed int         `json:"infra_failed"`
	MeanCostUSD float64     `json:"mean_cost_usd"`
	TrialIDs    []uuid.UUID `json:"trial_ids"`
}

type ExperimentDetail struct {
	ExperimentOut
	Spec   map[string]any `json:"spec"`
	Matrix []MatrixCell   `json:"matrix"` // [] until step 6, never null
}

type TrialOut struct {
	ID           uuid.UUID  `json:"id"`
	ExperimentID uuid.UUID  `json:"experiment_id"`
	AgentName    string     `json:"agent_name"`
	Model        string     `json:"model"`
	Seed         int        `json:"seed"`
	Status       string     `json:"status"`
	FailureKind  *string    `json:"failure_kind"`
	Error        *string    `json:"error"`
	ExitCode     *int       `json:"exit_code"`
	Attempts     int        `json:"attempts"`
	QueuedAt     time.Time  `json:"queued_at"`
	StartedAt    *time.Time `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at"`
	CostUSD      float64    `json:"cost_usd"`
	InputTokens  int64      `json:"input_tokens"`
	OutputTokens int64      `json:"output_tokens"`
	LLMCalls     int        `json:"llm_calls"`
	Score        *float64   `json:"score"`
}

type LLMCallOut struct {
	Seq          int              `json:"seq"`
	Provider     string           `json:"provider"`
	Model        string           `json:"model"`
	StartedAt    time.Time        `json:"started_at"`
	DurationMS   int              `json:"duration_ms"`
	StatusCode   int              `json:"status_code"`
	InputTokens  int              `json:"input_tokens"`
	OutputTokens int              `json:"output_tokens"`
	CostUSD      float64          `json:"cost_usd"`
	StopReason   *string          `json:"stop_reason"`
	ToolCalls    []map[string]any `json:"tool_calls"`
	Error        *string          `json:"error"`
}

type GradeOut struct {
	Grader  string         `json:"grader"`
	Passed  *bool          `json:"passed"`
	Score   *float64       `json:"score"`
	Details map[string]any `json:"details"`
}

type RunnerOut struct {
	ID              string    `json:"id"`
	Host            string    `json:"host"`
	Version         string    `json:"version"`
	Capacity        int       `json:"capacity"`
	Running         int       `json:"running"`
	LastHeartbeatAt time.Time `json:"last_heartbeat_at"`
	Healthy         bool      `json:"healthy"`
}

type FleetOut struct {
	Runners []RunnerOut  `json:"runners"`
	Counts  StatusCounts `json:"counts"`
}

// SubmitHuntRequest is a hunt file, already loaded by the CLI (a relative
// target repo is resolved there). Rebuild it with config.ParseHunt.
type SubmitHuntRequest struct {
	Spec map[string]any `json:"spec"`
}

type HuntOut struct {
	ID         uuid.UUID      `json:"id"`
	Name       string         `json:"name"`
	Phase      string         `json:"phase"`
	Error      *string        `json:"error"`
	CreatedAt  time.Time      `json:"created_at"`
	FinishedAt *time.Time     `json:"finished_at"`
	Hunt       *ExperimentOut `json:"hunt_experiment"`
	Verify     *ExperimentOut `json:"verify_experiment"`
}

type IssueOut struct {
	ID             uuid.UUID       `json:"id"`
	Ordinal        int             `json:"ordinal"`
	Family         string          `json:"family"`
	File           string          `json:"file"`
	StartLine      int             `json:"start_line"`
	EndLine        int             `json:"end_line"`
	Function       *string         `json:"function"`
	Severity       *string         `json:"severity"`
	Title          string          `json:"title"`
	FindingCount   int             `json:"finding_count"`
	HunterCount    int             `json:"hunter_count"`
	Status         string          `json:"status"`
	Verdict        json.RawMessage `json:"verdict"`
	VerifyTrialID  *uuid.UUID      `json:"verify_trial_id"`
	BenchmarkMatch string          `json:"benchmark_match"`
}

type HuntDetail struct {
	HuntOut
	Spec   map[string]any  `json:"spec"`
	Issues []IssueOut      `json:"issues"`
	Report json.RawMessage `json:"report"` // null until the hunt is done
}
