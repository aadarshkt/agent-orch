-- Row-level security (BUILD_GUIDE step 13): a second wall behind every
-- query's WHERE tenant_id. See internal/tenancy/rls.go for how the API
-- uses it.
--
-- The policies apply to the orch_tenant role, which the API switches to for
-- tenant-scoped requests. The table owner keeps seeing everything: it runs
-- migrations, looks up API keys before a tenant is known, and is what the
-- runner and the gateway (trusted, cross-tenant) connect as. Tables are not
-- FORCEd, so the owner bypasses the policies.

-- +goose Up

-- The role is cluster-wide; many schemas (one per test) may create it at once.
-- +goose StatementBegin
DO $$
BEGIN
    CREATE ROLE orch_tenant NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL;
END
$$;
-- +goose StatementEnd

-- A non-superuser owner needs membership to SET ROLE orch_tenant.
-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('GRANT orch_tenant TO %I', current_user);
EXCEPTION WHEN duplicate_object OR unique_violation OR insufficient_privilege THEN
    NULL;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO orch_tenant', current_schema());
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA %I TO orch_tenant', current_schema());
    EXECUTE format('GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA %I TO orch_tenant', current_schema());

    FOREACH t IN ARRAY ARRAY['memberships', 'api_keys', 'secrets', 'runtimes', 'task_sets', 'tasks',
        'experiments', 'trials', 'gateway_keys', 'grades', 'artifacts', 'trial_events', 'llm_calls']
    LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
            USING (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)
            WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)$p$, t);
    END LOOP;

    ALTER TABLE tenants ENABLE ROW LEVEL SECURITY;
    CREATE POLICY tenant_isolation ON tenants
        USING (id = nullif(current_setting('app.tenant_id', true), '')::uuid);
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['memberships', 'api_keys', 'secrets', 'runtimes', 'task_sets', 'tasks',
        'experiments', 'trials', 'gateway_keys', 'grades', 'artifacts', 'trial_events', 'llm_calls', 'tenants']
    LOOP
        EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %I', t);
        EXECUTE format('ALTER TABLE %I DISABLE ROW LEVEL SECURITY', t);
    END LOOP;
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM orch_tenant', current_schema());
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM orch_tenant', current_schema());
    EXECUTE format('REVOKE USAGE ON SCHEMA %I FROM orch_tenant', current_schema());
END
$$;
-- +goose StatementEnd
