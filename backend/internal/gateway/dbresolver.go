package gateway

// The production KeyResolver: gateway keys, budgets and spend in Postgres.

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// ProviderKeySource returns a tenant's real provider keys (provider ->
// key).
type ProviderKeySource func(ctx context.Context, tenantID uuid.UUID) (map[string]string, error)

// EnvProviderKeys is a ProviderKeySource that gives every tenant the keys
// in the gateway's own environment (ANTHROPIC_API_KEY, OPENAI_API_KEY,
// OPENROUTER_API_KEY). Fine for one tenant on a laptop; step 13 replaces it
// with each tenant's own encrypted keys.
func EnvProviderKeys(context.Context, uuid.UUID) (map[string]string, error) {
	keys := map[string]string{}
	for provider, name := range ProviderKeyNames {
		if v := os.Getenv(name); v != "" {
			keys[provider] = v
		}
	}
	return keys, nil
}

// TenantProviderKeys is the production ProviderKeySource: each tenant's
// own provider keys, stored encrypted as tenant secrets under the names in
// ProviderKeyNames (`orch admin set-secret <tenant> OPENROUTER_API_KEY`).
// With fallback set, a provider the tenant has no key for uses the
// gateway's environment instead (EnvProviderKeys): a convenience for a
// single-tenant laptop, never for a shared deployment.
func TenantProviderKeys(pool *pgxpool.Pool, box *tenancy.SecretBox, fallback bool) ProviderKeySource {
	names := make([]string, 0, len(ProviderKeyNames))
	for _, name := range ProviderKeyNames {
		names = append(names, name)
	}
	return func(ctx context.Context, tenantID uuid.UUID) (map[string]string, error) {
		secrets, err := tenancy.GetSecrets(ctx, pool, box, tenantID, names)
		if err != nil {
			return nil, err
		}
		keys := map[string]string{}
		for provider, name := range ProviderKeyNames {
			if v := secrets[name]; v != "" {
				keys[provider] = v
			}
		}
		if fallback {
			env, _ := EnvProviderKeys(ctx, tenantID)
			for provider, v := range env {
				if keys[provider] == "" {
					keys[provider] = v
				}
			}
		}
		return keys, nil
	}
}

// ProviderKeyNames are the secret (and env) names of each provider's key.
var ProviderKeyNames = map[string]string{
	"anthropic":   "ANTHROPIC_API_KEY",
	"openai":      "OPENAI_API_KEY",
	"openrouter":  "OPENROUTER_API_KEY",
	"opencode":    "OPENCODE_API_KEY",     // optional: free Zen models need none
	"commandcode": "COMMAND_CODE_API_KEY", // a Command Code account key (Studio)
	"local":       "LOCAL_LLM_API_KEY",    // optional: most self-hosted servers need none
}

type DBResolver struct {
	DB           *pgxpool.Pool
	ProviderKeys ProviderKeySource
}

// Resolve accepts a gk_ key whose row is unrevoked and unexpired, verifies
// its secret, and requires its trial to be running: a key outlives nothing.
func (d *DBResolver) Resolve(ctx context.Context, presented string) (*TrialAccess, error) {
	kind, prefix, _, err := tenancy.ParseKey(presented)
	if err != nil || kind != "gk" {
		return nil, nil
	}
	var hash string
	access := TrialAccess{}
	err = d.DB.QueryRow(ctx, `SELECT k.key_hash, k.tenant_id, k.trial_id, k.budget_usd, t.cost_usd
		FROM gateway_keys k JOIN trials t ON t.id = k.trial_id
		WHERE k.prefix = $1 AND k.revoked_at IS NULL AND k.expires_at > now() AND t.status = 'running'`,
		prefix).Scan(&hash, &access.TenantID, &access.TrialID, &access.BudgetUSD, &access.SpentUSD)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look up gateway key: %w", err)
	}
	if !tenancy.VerifyKey(presented, hash) {
		return nil, nil
	}
	access.ProviderKeys, err = d.ProviderKeys(ctx, access.TenantID)
	if err != nil {
		return nil, fmt.Errorf("provider keys: %w", err)
	}
	return &access, nil
}

// AddSpend adds one call's usage to the trial in one atomic UPDATE, so
// concurrent calls from one agent don't lose each other's spend.
func (d *DBResolver) AddSpend(ctx context.Context, trialID uuid.UUID, usd decimal.Decimal, inputTokens, outputTokens int) error {
	_, err := d.DB.Exec(ctx, `UPDATE trials SET cost_usd = cost_usd + $2,
		input_tokens = input_tokens + $3, output_tokens = output_tokens + $4 WHERE id = $1`,
		trialID, usd, inputTokens, outputTokens)
	return err
}

// NextSeq numbers the trial's calls with its llm_calls counter, so the
// numbering is shared by gateway replicas and survives restarts.
func (d *DBResolver) NextSeq(ctx context.Context, trialID uuid.UUID) (int, error) {
	var seq int
	err := d.DB.QueryRow(ctx, `UPDATE trials SET llm_calls = llm_calls + 1 WHERE id = $1
		RETURNING llm_calls - 1`, trialID).Scan(&seq)
	return seq, err
}
