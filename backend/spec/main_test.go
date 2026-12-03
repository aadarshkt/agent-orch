package spec

import (
	"os"
	"testing"

	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// TestMain gives the specs a key-hash pepper when the environment has none;
// the binaries refuse to start without one (tenancy.RequirePepper).
func TestMain(m *testing.M) {
	if os.Getenv(tenancy.PepperEnv) == "" {
		os.Setenv(tenancy.PepperEnv, "spec-test-pepper")
	}
	os.Exit(m.Run())
}
