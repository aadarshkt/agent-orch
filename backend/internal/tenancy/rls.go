package tenancy

// Row-level security, the second wall behind every query's WHERE tenant_id.
// BUILD_GUIDE step 13.
//
// Migration 00003 enables RLS on every tenant table with a policy that only
// shows rows whose tenant_id matches the app.tenant_id setting, and creates
// the orch_tenant role the policies apply to. The table owner (migrations,
// auth's key lookup, the runner, the gateway: trusted code that works
// across tenants) is not subject to the policies.
//
// ConfigureRLS makes the API's pool switch roles per acquired connection:
// a connection acquired with a Principal on its context runs as orch_tenant
// with app.tenant_id set to the principal's tenant, and is reset when it
// goes back to the pool. So a handler query that forgets its WHERE
// tenant_id still sees only its own tenant's rows.

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TenantRole is the role tenant-scoped connections run as.
const TenantRole = "orch_tenant"

// ConfigureRLS installs the pool hooks described above.
func ConfigureRLS(cfg *pgxpool.Config) {
	var scoped sync.Map // *pgx.Conn -> struct{}: connections switched to a tenant
	cfg.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		p, ok := PrincipalFrom(ctx)
		if !ok {
			return true, nil
		}
		// set_config(..., false) is SET at session level: it lasts across
		// the transactions this acquisition runs, and AfterRelease undoes it.
		_, err := conn.Exec(ctx, `SELECT set_config('role', $1, false), set_config('app.tenant_id', $2, false)`,
			TenantRole, p.TenantID.String())
		if err != nil {
			return false, err // destroy the connection; the query fails
		}
		scoped.Store(conn, struct{}{})
		return true, nil
	}
	cfg.AfterRelease = func(conn *pgx.Conn) bool {
		if _, ok := scoped.LoadAndDelete(conn); !ok {
			return true
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := conn.Exec(ctx, `SELECT set_config('role', 'none', false), set_config('app.tenant_id', '', false)`)
		// A connection that can't be reset must not serve another request.
		return err == nil
	}
	cfg.BeforeClose = func(conn *pgx.Conn) { scoped.Delete(conn) }
}
