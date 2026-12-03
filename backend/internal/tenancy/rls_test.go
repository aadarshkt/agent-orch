package tenancy

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
)

func TestRLSHidesOtherTenantsFromAQueryThatForgetsTheFilter(t *testing.T) {
	owner := dbtest.Fresh(t)
	scoped := dbtest.OpenAgain(t, owner, ConfigureRLS)
	ctx := context.Background()
	tenants := make([]uuid.UUID, 2)
	for i, slug := range []string{"a", "b"} {
		var taskSet uuid.UUID
		if err := owner.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ($1, $1) RETURNING id`, slug).Scan(&tenants[i]); err != nil {
			t.Fatal(err)
		}
		if err := owner.QueryRow(ctx, `INSERT INTO task_sets (tenant_id, name, version) VALUES ($1, 'ts', 'v') RETURNING id`, tenants[i]).Scan(&taskSet); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(ctx, `INSERT INTO experiments (tenant_id, name, spec, spec_hash, task_set_id)
			VALUES ($1, 'e', '{}', 'h', $2)`, tenants[i], taskSet); err != nil {
			t.Fatal(err)
		}
	}
	asA := WithPrincipal(ctx, Principal{TenantID: tenants[0], Role: "member"})

	var n int
	// No WHERE tenant_id: the bug RLS is there to contain.
	if err := scoped.QueryRow(asA, `SELECT count(*) FROM experiments`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("tenant a sees %d experiments, want only its own", n)
	}
	if err := scoped.QueryRow(asA, `SELECT count(*) FROM tenants`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("tenant a sees %d tenants (%v)", n, err)
	}
	// Writing a row for another tenant is refused too.
	if _, err := scoped.Exec(asA, `UPDATE experiments SET name = 'mine' WHERE tenant_id = $1`, tenants[1]); err != nil {
		t.Fatal(err)
	}
	var name string
	_ = owner.QueryRow(ctx, `SELECT name FROM experiments WHERE tenant_id = $1`, tenants[1]).Scan(&name)
	if name != "e" {
		t.Fatal("tenant a changed tenant b's experiment")
	}
	if _, err := scoped.Exec(asA, `INSERT INTO task_sets (tenant_id, name, version) VALUES ($1, 'x', 'v')`, tenants[1]); err == nil {
		t.Fatal("inserting a row for another tenant must fail")
	}
	// Without a principal the pool is the owner again: the reset worked.
	if err := scoped.QueryRow(ctx, `SELECT count(*) FROM experiments`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("an unscoped query sees %d (%v), want 2", n, err)
	}
}

func TestMonthlyBudget(t *testing.T) {
	pool := dbtest.Fresh(t)
	ctx := context.Background()
	var id uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO tenants (slug, name, monthly_budget_usd) VALUES ('a', 'a', 10) RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := CheckCanSubmit(ctx, pool, id, 5, 9.5); err != nil {
		t.Fatalf("within budget: %v", err)
	}
	if err := CheckCanSubmit(ctx, pool, id, 5, 10.5); err == nil {
		t.Fatal("an estimate past the monthly budget must be refused")
	}
}

func TestSecretStorageRoundTrip(t *testing.T) {
	pool := dbtest.Fresh(t)
	ctx := context.Background()
	box, _ := NewSecretBox(make([]byte, 32))
	var id uuid.UUID
	_ = pool.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ('a', 'a') RETURNING id`).Scan(&id)
	if err := PutSecret(ctx, pool, box, id, "OPENROUTER_API_KEY", "sk-or-1"); err != nil {
		t.Fatal(err)
	}
	if err := PutSecret(ctx, pool, box, id, "OPENROUTER_API_KEY", "sk-or-2"); err != nil {
		t.Fatal(err)
	}
	got, err := GetSecrets(ctx, pool, box, id, []string{"OPENROUTER_API_KEY", "MISSING"})
	if err != nil || len(got) != 1 || got["OPENROUTER_API_KEY"] != "sk-or-2" {
		t.Fatalf("got %v, %v", got, err)
	}
	var raw []byte
	_ = pool.QueryRow(ctx, `SELECT ciphertext FROM secrets`).Scan(&raw)
	if string(raw) == "sk-or-2" || len(raw) < 13 || raw[0] != 1 {
		t.Fatal("the stored value must be a versioned ciphertext")
	}
}
