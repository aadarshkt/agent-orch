-- The eval platform's schema. Defaults live in the database, so an INSERT
-- names only the columns it cares about.

-- +goose Up

-- ── Tenancy ─────────────────────────────────────────────────────────────

CREATE TABLE tenants (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    slug                  varchar(64)  NOT NULL UNIQUE,
    name                  varchar(200) NOT NULL,
    -- Quotas. The scheduler never runs more than this many of the tenant's
    -- trials at once, however many it has queued.
    max_concurrent_trials integer      NOT NULL DEFAULT 50,
    monthly_budget_usd    numeric(12, 6),
    created_at            timestamptz  NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email      varchar(320) NOT NULL UNIQUE,
    name       varchar(200),
    created_at timestamptz  NOT NULL DEFAULT now()
);

CREATE TABLE memberships (
    tenant_id uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    user_id   uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role      varchar(16) NOT NULL DEFAULT 'member', -- owner | member | viewer
    PRIMARY KEY (tenant_id, user_id)
);

-- A credential for the API and CLI. Only a hash of the secret is stored.
-- The key is shown once as ak_<prefix>_<secret>; prefix finds the row
-- without scanning, and key_hash verifies the secret.
CREATE TABLE api_keys (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    user_id      uuid         REFERENCES users (id) ON DELETE SET NULL,
    name         varchar(200) NOT NULL,
    prefix       varchar(16)  NOT NULL UNIQUE,
    key_hash     varchar(200) NOT NULL,
    role         varchar(16)  NOT NULL DEFAULT 'member',
    created_at   timestamptz  NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at   timestamptz
);
CREATE INDEX ix_api_keys_tenant_id ON api_keys (tenant_id);

-- A tenant secret (provider API key, GitHub token), encrypted at rest.
CREATE TABLE secrets (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name       varchar(200) NOT NULL,
    ciphertext bytea        NOT NULL,
    created_at timestamptz  NOT NULL DEFAULT now(),
    updated_at timestamptz  NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);
CREATE INDEX ix_secrets_tenant_id ON secrets (tenant_id);

-- ── Definitions ─────────────────────────────────────────────────────────

-- A tenant's agent harness image (config.RuntimeSpec).
CREATE TABLE runtimes (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name         varchar(200) NOT NULL,
    spec         jsonb        NOT NULL,
    -- Resolved when first used, so every trial of an experiment runs the
    -- same bytes even if the tag moves.
    image_digest varchar(100),
    created_at   timestamptz  NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);
CREATE INDEX ix_runtimes_tenant_id ON runtimes (tenant_id);

CREATE TABLE task_sets (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name       varchar(200) NOT NULL,
    version    varchar(64)  NOT NULL, -- content hash of its tasks
    created_at timestamptz  NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name, version)
);
CREATE INDEX ix_task_sets_tenant_id ON task_sets (tenant_id);

CREATE TABLE tasks (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    task_set_id uuid         NOT NULL REFERENCES task_sets (id) ON DELETE CASCADE,
    external_id varchar(128) NOT NULL, -- TaskSpec.ID
    spec        jsonb        NOT NULL,
    spec_hash   varchar(64)  NOT NULL,
    UNIQUE (task_set_id, external_id)
);
CREATE INDEX ix_tasks_tenant_id ON tasks (tenant_id);
CREATE INDEX ix_tasks_task_set_id ON tasks (task_set_id);

-- ── Execution ───────────────────────────────────────────────────────────

CREATE TABLE experiments (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name        varchar(200) NOT NULL,
    spec        jsonb        NOT NULL,
    spec_hash   varchar(64)  NOT NULL,
    task_set_id uuid         NOT NULL REFERENCES task_sets (id),
    status      varchar(16)  NOT NULL DEFAULT 'queued', -- queued | running | finished | cancelled
    created_by  uuid,
    created_at  timestamptz  NOT NULL DEFAULT now(),
    finished_at timestamptz
);
CREATE INDEX ix_experiments_tenant_id ON experiments (tenant_id);

-- One sandboxed agent run: task x agent x model x seed. See db.Trial for the
-- lifecycle and what failure_kind means.
CREATE TABLE trials (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id        uuid           NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    experiment_id    uuid           NOT NULL REFERENCES experiments (id) ON DELETE CASCADE,
    task_id          uuid           NOT NULL REFERENCES tasks (id),
    agent_name       varchar(200)   NOT NULL,
    runtime_name     varchar(200)   NOT NULL,
    model            varchar(200)   NOT NULL,
    seed             integer        NOT NULL DEFAULT 0,
    fingerprint      varchar(64)    NOT NULL,
    plan             jsonb          NOT NULL, -- the expanded TrialPlan

    status           varchar(16)    NOT NULL DEFAULT 'queued',
    failure_kind     varchar(16),
    error            text,
    exit_code        integer,
    priority         integer        NOT NULL DEFAULT 0,
    attempts         integer        NOT NULL DEFAULT 0,
    max_attempts     integer        NOT NULL DEFAULT 3,
    cancel_requested boolean        NOT NULL DEFAULT false,

    lease_owner      varchar(200),
    lease_expires_at timestamptz,

    queued_at        timestamptz    NOT NULL DEFAULT now(),
    started_at       timestamptz,
    finished_at      timestamptz,

    cost_usd         numeric(12, 6) NOT NULL DEFAULT 0,
    input_tokens     bigint         NOT NULL DEFAULT 0,
    output_tokens    bigint         NOT NULL DEFAULT 0,
    llm_calls        integer        NOT NULL DEFAULT 0,
    score            double precision
);
CREATE INDEX ix_trials_tenant_id ON trials (tenant_id);
CREATE INDEX ix_trials_fingerprint ON trials (fingerprint);
CREATE INDEX ix_trials_claim ON trials (status, priority, queued_at);
CREATE INDEX ix_trials_lease ON trials (status, lease_expires_at);
CREATE INDEX ix_trials_experiment ON trials (experiment_id, status);

-- A per-trial model key. The sandbox holds this, never a provider key.
CREATE TABLE gateway_keys (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid           NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    trial_id   uuid           NOT NULL REFERENCES trials (id) ON DELETE CASCADE,
    prefix     varchar(16)    NOT NULL UNIQUE,
    key_hash   varchar(200)   NOT NULL,
    budget_usd numeric(12, 6),
    expires_at timestamptz    NOT NULL,
    revoked_at timestamptz
);
CREATE INDEX ix_gateway_keys_tenant_id ON gateway_keys (tenant_id);
CREATE INDEX ix_gateway_keys_trial_id ON gateway_keys (trial_id);

CREATE TABLE grades (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    trial_id   uuid         NOT NULL REFERENCES trials (id) ON DELETE CASCADE,
    grader     varchar(200) NOT NULL,
    passed     boolean,
    score      double precision,
    details    jsonb        NOT NULL DEFAULT '{}',
    created_at timestamptz  NOT NULL DEFAULT now(),
    UNIQUE (trial_id, grader)
);
CREATE INDEX ix_grades_tenant_id ON grades (tenant_id);

CREATE TABLE artifacts (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid          NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    trial_id    uuid          NOT NULL REFERENCES trials (id) ON DELETE CASCADE,
    name        varchar(500)  NOT NULL,
    size        bigint        NOT NULL,
    storage_key varchar(1000) NOT NULL,
    created_at  timestamptz   NOT NULL DEFAULT now(),
    UNIQUE (trial_id, name)
);
CREATE INDEX ix_artifacts_tenant_id ON artifacts (tenant_id);

-- ── Trace data (written through telemetry.Sink) ─────────────────────────

-- Lifecycle and log events of one trial, ordered by seq within it.
CREATE TABLE trial_events (
    id        bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    tenant_id uuid        NOT NULL,
    trial_id  uuid        NOT NULL,
    seq       integer     NOT NULL,
    ts        timestamptz NOT NULL,
    kind      varchar(32) NOT NULL, -- status | log | tool | note
    data      jsonb       NOT NULL
);
CREATE INDEX ix_trial_events_tenant_id ON trial_events (tenant_id);
CREATE INDEX ix_trial_events_trial_seq ON trial_events (trial_id, seq);

-- One model request the gateway proxied. Bodies live in object storage.
CREATE TABLE llm_calls (
    id            bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    tenant_id     uuid           NOT NULL,
    trial_id      uuid           NOT NULL,
    seq           integer        NOT NULL,
    provider      varchar(32)    NOT NULL,
    model         varchar(200)   NOT NULL,
    started_at    timestamptz    NOT NULL,
    duration_ms   integer        NOT NULL,
    status_code   integer        NOT NULL,
    input_tokens  integer        NOT NULL DEFAULT 0,
    output_tokens integer        NOT NULL DEFAULT 0,
    cost_usd      numeric(12, 6) NOT NULL DEFAULT 0,
    stop_reason   varchar(64),
    tool_calls    jsonb          NOT NULL DEFAULT '[]', -- [{name, args_preview}]
    request_key   varchar(1000),
    response_key  varchar(1000),
    error         text
);
CREATE INDEX ix_llm_calls_tenant_id ON llm_calls (tenant_id);
CREATE INDEX ix_llm_calls_trial_seq ON llm_calls (trial_id, seq);

-- ── Fleet ───────────────────────────────────────────────────────────────

-- A data-plane host process. Silent past its heartbeat window = dead.
CREATE TABLE runners (
    id                varchar(200) PRIMARY KEY,
    host              varchar(255) NOT NULL,
    version           varchar(64)  NOT NULL DEFAULT 'dev',
    capacity          integer      NOT NULL,
    running           integer      NOT NULL DEFAULT 0,
    labels            jsonb        NOT NULL DEFAULT '{}',
    started_at        timestamptz  NOT NULL DEFAULT now(),
    last_heartbeat_at timestamptz  NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE runners;
DROP TABLE llm_calls;
DROP TABLE trial_events;
DROP TABLE artifacts;
DROP TABLE grades;
DROP TABLE gateway_keys;
DROP TABLE trials;
DROP TABLE experiments;
DROP TABLE tasks;
DROP TABLE task_sets;
DROP TABLE runtimes;
DROP TABLE secrets;
DROP TABLE api_keys;
DROP TABLE memberships;
DROP TABLE users;
DROP TABLE tenants;
