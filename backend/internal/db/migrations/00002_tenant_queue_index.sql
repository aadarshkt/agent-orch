-- Claim (BUILD_GUIDE step 11) reads the head of each tenant's queue and
-- counts each tenant's leased and running trials. This index serves both
-- without scanning every queued trial on each claim.

-- +goose Up
CREATE INDEX ix_trials_tenant_queue ON trials (tenant_id, status, priority DESC, queued_at, id);

-- +goose Down
DROP INDEX ix_trials_tenant_queue;
