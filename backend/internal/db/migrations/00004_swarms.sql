-- Security swarm mode (docs/GOALS.md step 1). A swarm runs as three
-- ordinary experiments (discover, verify, replay) that point back at it;
-- findings and their deduplicated groups are first-class rows.

-- +goose Up

CREATE TABLE swarms (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name        varchar(200) NOT NULL,
    spec        jsonb        NOT NULL, -- config.SwarmSpec
    -- discover | verify | replay | done | failed | cancelled
    phase       varchar(16)  NOT NULL DEFAULT 'discover',
    error       text,
    created_by  uuid,
    created_at  timestamptz  NOT NULL DEFAULT now(),
    finished_at timestamptz
);
CREATE INDEX ix_swarms_tenant_id ON swarms (tenant_id);
CREATE INDEX ix_swarms_phase ON swarms (phase);

-- Which swarm phase an experiment runs, if any. Set by the platform, never
-- by the experiment file, so a tenant can't attach an experiment to a swarm.
ALTER TABLE experiments
    ADD COLUMN swarm_id    uuid REFERENCES swarms (id) ON DELETE CASCADE,
    ADD COLUMN swarm_phase varchar(16);
CREATE INDEX ix_experiments_swarm ON experiments (swarm_id, swarm_phase);

-- A set of findings that describe the same issue, merged by
-- internal/swarm.Dedup. Verification and replay work per group.
CREATE TABLE finding_groups (
    id                     uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id              uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    swarm_id               uuid         NOT NULL REFERENCES swarms (id) ON DELETE CASCADE,
    key                    varchar(600) NOT NULL,
    title                  text         NOT NULL,
    cwe                    varchar(64)  NOT NULL DEFAULT '',
    severity               varchar(16)  NOT NULL DEFAULT '',
    file                   varchar(500) NOT NULL DEFAULT '',
    line_start             integer,
    line_end               integer,
    description            text         NOT NULL DEFAULT '',
    size                   integer      NOT NULL DEFAULT 1, -- findings merged into it
    verify_trial_id        uuid REFERENCES trials (id) ON DELETE SET NULL,
    -- {path: content} the verifying agent left in out/poc/; NULL = none
    poc                    jsonb,
    vuln_replay_trial_id   uuid REFERENCES trials (id) ON DELETE SET NULL,
    fixed_replay_trial_id  uuid REFERENCES trials (id) ON DELETE SET NULL,
    -- PoC worked in a clean checkout of target.commit (NULL = not replayed)
    confirmed              boolean,
    -- PoC still worked at target.fixed_commit (NULL = not replayed there)
    fixed_replay_passed    boolean,
    created_at             timestamptz  NOT NULL DEFAULT now()
);
CREATE INDEX ix_finding_groups_tenant_id ON finding_groups (tenant_id);
CREATE INDEX ix_finding_groups_swarm ON finding_groups (swarm_id);
CREATE INDEX ix_finding_groups_verify ON finding_groups (verify_trial_id);

-- One issue one discovery agent reported in out/findings.json.
CREATE TABLE findings (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    swarm_id    uuid         NOT NULL REFERENCES swarms (id) ON DELETE CASCADE,
    trial_id    uuid         NOT NULL REFERENCES trials (id) ON DELETE CASCADE,
    group_id    uuid REFERENCES finding_groups (id) ON DELETE SET NULL,
    scope       varchar(64)  NOT NULL DEFAULT '',
    title       text         NOT NULL,
    cwe         varchar(64)  NOT NULL DEFAULT '',
    severity    varchar(16)  NOT NULL DEFAULT '',
    file        varchar(500) NOT NULL DEFAULT '',
    line_start  integer,
    line_end    integer,
    description text         NOT NULL DEFAULT '',
    evidence    text         NOT NULL DEFAULT '',
    poc_hint    text         NOT NULL DEFAULT '',
    created_at  timestamptz  NOT NULL DEFAULT now()
);
CREATE INDEX ix_findings_tenant_id ON findings (tenant_id);
CREATE INDEX ix_findings_swarm ON findings (swarm_id);
CREATE INDEX ix_findings_trial ON findings (trial_id);

-- Row-level security, as in 00003: GRANT ... ON ALL TABLES there only
-- covered the tables that existed then.
-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['swarms', 'finding_groups', 'findings']
    LOOP
        EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO orch_tenant', t);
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
DROP TABLE finding_groups;
DROP INDEX ix_experiments_swarm;
ALTER TABLE experiments DROP COLUMN swarm_phase, DROP COLUMN swarm_id;
DROP TABLE swarms;
