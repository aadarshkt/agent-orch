package db

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// One struct per table, field for column, so `SELECT *` scans with
// pgx.RowToStructByName. Nullable columns are pointers (or
// decimal.NullDecimal); JSONB columns are json.RawMessage, decoded where
// they're used. The SQL with comments is in migrations/.

// ── Tenancy ──────────────────────────────────────────────────────────────

type Tenant struct {
	ID   uuid.UUID `db:"id"`
	Slug string    `db:"slug"`
	Name string    `db:"name"`
	// Quotas. The scheduler never runs more than this many of the tenant's
	// trials at once, however many it has queued.
	MaxConcurrentTrials int                 `db:"max_concurrent_trials"`
	MonthlyBudgetUSD    decimal.NullDecimal `db:"monthly_budget_usd"`
	CreatedAt           time.Time           `db:"created_at"`
}

type User struct {
	ID        uuid.UUID `db:"id"`
	Email     string    `db:"email"`
	Name      *string   `db:"name"`
	CreatedAt time.Time `db:"created_at"`
}

type Membership struct {
	TenantID uuid.UUID `db:"tenant_id"`
	UserID   uuid.UUID `db:"user_id"`
	Role     string    `db:"role"` // owner | member | viewer
}

// APIKey is a credential for the API and CLI. Only a hash of the secret is
// stored. The key is shown once as ak_<prefix>_<secret>; Prefix finds the
// row without scanning, and KeyHash verifies the secret.
type APIKey struct {
	ID         uuid.UUID  `db:"id"`
	TenantID   uuid.UUID  `db:"tenant_id"`
	UserID     *uuid.UUID `db:"user_id"`
	Name       string     `db:"name"`
	Prefix     string     `db:"prefix"`
	KeyHash    string     `db:"key_hash"`
	Role       string     `db:"role"`
	CreatedAt  time.Time  `db:"created_at"`
	LastUsedAt *time.Time `db:"last_used_at"`
	RevokedAt  *time.Time `db:"revoked_at"`
}

// Secret is a tenant secret (provider API key, GitHub token), encrypted at
// rest.
type Secret struct {
	ID         uuid.UUID `db:"id"`
	TenantID   uuid.UUID `db:"tenant_id"`
	Name       string    `db:"name"`
	Ciphertext []byte    `db:"ciphertext"`
	CreatedAt  time.Time `db:"created_at"`
	UpdatedAt  time.Time `db:"updated_at"`
}

// ── Definitions ──────────────────────────────────────────────────────────

// Runtime is a tenant's agent harness image (config.RuntimeSpec).
type Runtime struct {
	ID       uuid.UUID       `db:"id"`
	TenantID uuid.UUID       `db:"tenant_id"`
	Name     string          `db:"name"`
	Spec     json.RawMessage `db:"spec"`
	// Resolved when first used, so every trial of an experiment runs the
	// same bytes even if the tag moves.
	ImageDigest *string   `db:"image_digest"`
	CreatedAt   time.Time `db:"created_at"`
}

type TaskSet struct {
	ID        uuid.UUID `db:"id"`
	TenantID  uuid.UUID `db:"tenant_id"`
	Name      string    `db:"name"`
	Version   string    `db:"version"` // content hash of its tasks
	CreatedAt time.Time `db:"created_at"`
}

type Task struct {
	ID         uuid.UUID       `db:"id"`
	TenantID   uuid.UUID       `db:"tenant_id"`
	TaskSetID  uuid.UUID       `db:"task_set_id"`
	ExternalID string          `db:"external_id"` // config.TaskSpec.ID
	Spec       json.RawMessage `db:"spec"`
	SpecHash   string          `db:"spec_hash"`
}

// ── Execution ────────────────────────────────────────────────────────────

type Experiment struct {
	ID        uuid.UUID       `db:"id"`
	TenantID  uuid.UUID       `db:"tenant_id"`
	Name      string          `db:"name"`
	Spec      json.RawMessage `db:"spec"`
	SpecHash  string          `db:"spec_hash"`
	TaskSetID uuid.UUID       `db:"task_set_id"`
	// queued | running | finished | cancelled
	Status     string     `db:"status"`
	CreatedBy  *uuid.UUID `db:"created_by"`
	CreatedAt  time.Time  `db:"created_at"`
	FinishedAt *time.Time `db:"finished_at"`
	// Set when the experiment is one phase of a swarm (migration 00004).
	SwarmID    *uuid.UUID `db:"swarm_id"`
	SwarmPhase *string    `db:"swarm_phase"`
}

// Trial is one sandboxed agent run: task x agent x model x seed.
//
// Lifecycle: queued -> leased -> running -> succeeded | failed | cancelled.
// A runner holds a trial through a lease it must keep renewing; a lease that
// expires (the runner died) puts the trial back to queued, until Attempts
// reaches MaxAttempts.
//
// FailureKind keeps infrastructure out of model scores:
//
//	infra    image pull, sandbox crash, lost lease: never the model's fault
//	agent    the harness exited non-zero or produced nothing gradable
//	timeout  ran past limits.timeout
//	budget   the gateway cut it off at the cost limit
type Trial struct {
	ID           uuid.UUID       `db:"id"`
	TenantID     uuid.UUID       `db:"tenant_id"`
	ExperimentID uuid.UUID       `db:"experiment_id"`
	TaskID       uuid.UUID       `db:"task_id"`
	AgentName    string          `db:"agent_name"`
	RuntimeName  string          `db:"runtime_name"`
	Model        string          `db:"model"`
	Seed         int             `db:"seed"`
	Fingerprint  string          `db:"fingerprint"`
	Plan         json.RawMessage `db:"plan"` // the expanded experiments.TrialPlan

	Status          string  `db:"status"`
	FailureKind     *string `db:"failure_kind"`
	Error           *string `db:"error"`
	ExitCode        *int    `db:"exit_code"`
	Priority        int     `db:"priority"`
	Attempts        int     `db:"attempts"`
	MaxAttempts     int     `db:"max_attempts"`
	CancelRequested bool    `db:"cancel_requested"`

	LeaseOwner     *string    `db:"lease_owner"`
	LeaseExpiresAt *time.Time `db:"lease_expires_at"`

	QueuedAt   time.Time  `db:"queued_at"`
	StartedAt  *time.Time `db:"started_at"`
	FinishedAt *time.Time `db:"finished_at"`

	CostUSD      decimal.Decimal `db:"cost_usd"`
	InputTokens  int64           `db:"input_tokens"`
	OutputTokens int64           `db:"output_tokens"`
	LLMCalls     int             `db:"llm_calls"`
	Score        *float64        `db:"score"`
}

// GatewayKey is a per-trial model key. The sandbox holds this, never a
// provider key. It is valid only while the trial runs; the gateway maps it
// to the tenant's real provider key and charges the trial's budget.
type GatewayKey struct {
	ID        uuid.UUID           `db:"id"`
	TenantID  uuid.UUID           `db:"tenant_id"`
	TrialID   uuid.UUID           `db:"trial_id"`
	Prefix    string              `db:"prefix"`
	KeyHash   string              `db:"key_hash"`
	BudgetUSD decimal.NullDecimal `db:"budget_usd"`
	ExpiresAt time.Time           `db:"expires_at"`
	RevokedAt *time.Time          `db:"revoked_at"`
}

type Grade struct {
	ID        uuid.UUID       `db:"id"`
	TenantID  uuid.UUID       `db:"tenant_id"`
	TrialID   uuid.UUID       `db:"trial_id"`
	Grader    string          `db:"grader"`
	Passed    *bool           `db:"passed"`
	Score     *float64        `db:"score"`
	Details   json.RawMessage `db:"details"`
	CreatedAt time.Time       `db:"created_at"`
}

type Artifact struct {
	ID         uuid.UUID `db:"id"`
	TenantID   uuid.UUID `db:"tenant_id"`
	TrialID    uuid.UUID `db:"trial_id"`
	Name       string    `db:"name"`
	Size       int64     `db:"size"`
	StorageKey string    `db:"storage_key"`
	CreatedAt  time.Time `db:"created_at"`
}

// ── Trace data (written through telemetry.Sink) ─────────────────────────

// TrialEvent is a lifecycle or log event of one trial, ordered by Seq within
// it.
type TrialEvent struct {
	ID       int64           `db:"id"`
	TenantID uuid.UUID       `db:"tenant_id"`
	TrialID  uuid.UUID       `db:"trial_id"`
	Seq      int             `db:"seq"`
	TS       time.Time       `db:"ts"`
	Kind     string          `db:"kind"` // status | log | tool | note
	Data     json.RawMessage `db:"data"`
}

// LLMCall is one model request the gateway proxied. Bodies live in object
// storage.
type LLMCall struct {
	ID           int64           `db:"id"`
	TenantID     uuid.UUID       `db:"tenant_id"`
	TrialID      uuid.UUID       `db:"trial_id"`
	Seq          int             `db:"seq"`
	Provider     string          `db:"provider"`
	Model        string          `db:"model"`
	StartedAt    time.Time       `db:"started_at"`
	DurationMS   int             `db:"duration_ms"`
	StatusCode   int             `db:"status_code"`
	InputTokens  int             `db:"input_tokens"`
	OutputTokens int             `db:"output_tokens"`
	CostUSD      decimal.Decimal `db:"cost_usd"`
	StopReason   *string         `db:"stop_reason"`
	ToolCalls    json.RawMessage `db:"tool_calls"` // [{name, args_preview}]
	RequestKey   *string         `db:"request_key"`
	ResponseKey  *string         `db:"response_key"`
	Error        *string         `db:"error"`
}

// ── Fleet ────────────────────────────────────────────────────────────────

// Runner is a data-plane host process. Silent past its heartbeat window =
// dead.
type Runner struct {
	ID              string          `db:"id"`
	Host            string          `db:"host"`
	Version         string          `db:"version"`
	Capacity        int             `db:"capacity"`
	Running         int             `db:"running"`
	Labels          json.RawMessage `db:"labels"`
	StartedAt       time.Time       `db:"started_at"`
	LastHeartbeatAt time.Time       `db:"last_heartbeat_at"`
}

// ── Swarms (migration 00004) ────────────────────────────────────────────

// Swarm is one security audit: a repo at a commit, run as discover, verify
// and replay experiments (internal/swarm).
type Swarm struct {
	ID         uuid.UUID       `db:"id"`
	TenantID   uuid.UUID       `db:"tenant_id"`
	Name       string          `db:"name"`
	Spec       json.RawMessage `db:"spec"`
	Phase      string          `db:"phase"` // discover | verify | replay | done | failed | cancelled
	Error      *string         `db:"error"`
	CreatedBy  *uuid.UUID      `db:"created_by"`
	CreatedAt  time.Time       `db:"created_at"`
	FinishedAt *time.Time      `db:"finished_at"`
}

// FindingGroup is a deduplicated issue: the unit that is verified and
// replayed.
type FindingGroup struct {
	ID                 uuid.UUID       `db:"id"`
	TenantID           uuid.UUID       `db:"tenant_id"`
	SwarmID            uuid.UUID       `db:"swarm_id"`
	Key                string          `db:"key"`
	Title              string          `db:"title"`
	CWE                string          `db:"cwe"`
	Severity           string          `db:"severity"`
	File               string          `db:"file"`
	LineStart          *int            `db:"line_start"`
	LineEnd            *int            `db:"line_end"`
	Description        string          `db:"description"`
	Size               int             `db:"size"`
	VerifyTrialID      *uuid.UUID      `db:"verify_trial_id"`
	PoC                json.RawMessage `db:"poc"` // {path: content}, or NULL
	VulnReplayTrialID  *uuid.UUID      `db:"vuln_replay_trial_id"`
	FixedReplayTrialID *uuid.UUID      `db:"fixed_replay_trial_id"`
	Confirmed          *bool           `db:"confirmed"`
	FixedReplayPassed  *bool           `db:"fixed_replay_passed"`
	CreatedAt          time.Time       `db:"created_at"`
}

// Finding is one issue one discovery agent reported.
type Finding struct {
	ID          uuid.UUID  `db:"id"`
	TenantID    uuid.UUID  `db:"tenant_id"`
	SwarmID     uuid.UUID  `db:"swarm_id"`
	TrialID     uuid.UUID  `db:"trial_id"`
	GroupID     *uuid.UUID `db:"group_id"`
	Scope       string     `db:"scope"`
	Title       string     `db:"title"`
	CWE         string     `db:"cwe"`
	Severity    string     `db:"severity"`
	File        string     `db:"file"`
	LineStart   *int       `db:"line_start"`
	LineEnd     *int       `db:"line_end"`
	Description string     `db:"description"`
	Evidence    string     `db:"evidence"`
	PoCHint     string     `db:"poc_hint"`
	CreatedAt   time.Time  `db:"created_at"`
}
