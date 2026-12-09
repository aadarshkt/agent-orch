-- Vulnerability hunts (docs/HUNT_BUILD_GUIDE.md). A hunt drives two
-- ordinary experiments, hunting then verifying; these tables hold what the
-- pipeline learned between and after them.

-- +goose Up

-- One hunt. phase moves hunting -> verifying -> done (or failed,
-- cancelled); internal/hunt's reconciler advances it, and every advance is
-- one transaction with its side effects.
CREATE TABLE hunts (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id            uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name                 varchar(200) NOT NULL,
    spec                 jsonb        NOT NULL, -- config.HuntSpec
    phase                varchar(16)  NOT NULL DEFAULT 'hunting',
    error                text,
    hunt_experiment_id   uuid         REFERENCES experiments (id),
    verify_experiment_id uuid         REFERENCES experiments (id),
    report               jsonb,
    created_by           uuid,
    created_at           timestamptz  NOT NULL DEFAULT now(),
    updated_at           timestamptz  NOT NULL DEFAULT now(),
    finished_at          timestamptz
);
CREATE INDEX ix_hunts_tenant_id ON hunts (tenant_id);
CREATE INDEX ix_hunts_active ON hunts (phase) WHERE phase IN ('hunting', 'verifying');

-- A distinct bug after dedup: a cluster of findings, verified once through
-- its representative.
CREATE TABLE issues (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    hunt_id           uuid         NOT NULL REFERENCES hunts (id) ON DELETE CASCADE,
    ordinal           integer      NOT NULL, -- 1-based rank: verification order
    family            varchar(32)  NOT NULL,
    file              varchar(500) NOT NULL,
    start_line        integer      NOT NULL,
    end_line          integer      NOT NULL,
    function          varchar(300),
    severity          varchar(16),
    representative    jsonb        NOT NULL, -- the hunt.Finding the verifier gets
    finding_count     integer      NOT NULL,
    hunter_count      integer      NOT NULL, -- distinct trials that reported it
    -- pending | verifying | confirmed | rejected | unverifiable | skipped
    status            varchar(16)  NOT NULL DEFAULT 'pending',
    verdict           jsonb        NOT NULL DEFAULT '{}', -- the PoC grader's details
    verify_task       varchar(128), -- the verify experiment's task id
    verify_trial_id   uuid         REFERENCES trials (id) ON DELETE SET NULL,
    benchmark_match   varchar(16)  NOT NULL DEFAULT 'none', -- none | located | proved
    created_at        timestamptz  NOT NULL DEFAULT now(),
    UNIQUE (hunt_id, ordinal)
);
CREATE INDEX ix_issues_tenant_id ON issues (tenant_id);

-- One hunter's claim, as parsed from its findings file.
CREATE TABLE findings (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    hunt_id    uuid         NOT NULL REFERENCES hunts (id) ON DELETE CASCADE,
    trial_id   uuid         NOT NULL REFERENCES trials (id) ON DELETE CASCADE,
    idx        integer      NOT NULL, -- position among the trial's kept findings
    title      varchar(250) NOT NULL,
    cwe        varchar(16)  NOT NULL,
    family     varchar(32)  NOT NULL,
    file       varchar(500) NOT NULL,
    start_line integer      NOT NULL,
    end_line   integer      NOT NULL,
    function   varchar(300),
    severity   varchar(16),
    confidence double precision,
    finding    jsonb        NOT NULL, -- the whole hunt.Finding
    issue_id   uuid         REFERENCES issues (id) ON DELETE SET NULL,
    created_at timestamptz  NOT NULL DEFAULT now(),
    UNIQUE (trial_id, idx)
);
CREATE INDEX ix_findings_tenant_id ON findings (tenant_id);
CREATE INDEX ix_findings_hunt_id ON findings (hunt_id);

-- Row-level security, as in 00003.
-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON hunts, issues, findings TO orch_tenant');
    FOREACH t IN ARRAY ARRAY['hunts', 'issues', 'findings']
    LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
            USING (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)
            WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)$p$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE findings;
DROP TABLE issues;
DROP TABLE hunts;
