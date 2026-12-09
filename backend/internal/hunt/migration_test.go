package hunt

import (
	"context"
	"testing"

	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
)

// The hunt tables exist after migration and are under row-level security.
func TestHuntTablesMigrate(t *testing.T) {
	pool := dbtest.Fresh(t)
	for _, table := range []string{"hunts", "issues", "findings"} {
		var rls bool
		err := pool.QueryRow(context.Background(),
			`SELECT relrowsecurity FROM pg_class WHERE oid = to_regclass($1)`, table).Scan(&rls)
		if err != nil || !rls {
			t.Errorf("%s: rls=%v err=%v", table, rls, err)
		}
	}
}
