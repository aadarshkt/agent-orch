package spec

// Milestone 1: API keys, secrets, and tenant isolation at the API.
// BUILD_GUIDE steps 1 (keys, auth), 2 (the routes these use) and 13 (secrets).

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/api"
	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
	"github.com/aadarshkt/agent-orch/backend/internal/spectest"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// ── API keys ─────────────────────────────────────────────────────────────

func TestKeyFormatAndParse(t *testing.T) {
	defer spectest.Guard(t)
	key := tenancy.GenerateKey("ak")
	kind, prefix, secret, err := tenancy.ParseKey(key.Plaintext)
	spectest.Must(t, err)
	if kind != "ak" || prefix != key.Prefix || len(prefix) != 8 {
		t.Fatalf("kind %q, prefix %q (key prefix %q)", kind, prefix, key.Prefix)
	}
	if _, err := hex.DecodeString(prefix); err != nil {
		t.Fatalf("prefix %q is not hex", prefix)
	}
	if len(secret) < 32 {
		t.Fatalf("secret is only %d chars", len(secret))
	}
	if key.Plaintext != "ak_"+prefix+"_"+secret {
		t.Fatalf("plaintext %q", key.Plaintext)
	}
}

func TestHashVerifiesOnlyTheRightSecret(t *testing.T) {
	defer spectest.Guard(t)
	key, other := tenancy.GenerateKey("ak"), tenancy.GenerateKey("ak")
	if key.Plaintext == other.Plaintext || key.Prefix == other.Prefix {
		t.Fatal("two keys must differ")
	}
	_, _, secret, err := tenancy.ParseKey(key.Plaintext)
	spectest.Must(t, err)
	if strings.Contains(key.KeyHash, secret) {
		t.Fatal("the hash must not contain the secret")
	}
	if !tenancy.VerifyKey(key.Plaintext, key.KeyHash) {
		t.Fatal("the right key must verify")
	}
	if tenancy.VerifyKey(other.Plaintext, key.KeyHash) {
		t.Fatal("another key must not verify")
	}
	last := key.Plaintext[len(key.Plaintext)-1:]
	flipped := "A"
	if last == "A" {
		flipped = "B"
	}
	if tenancy.VerifyKey(key.Plaintext[:len(key.Plaintext)-1]+flipped, key.KeyHash) {
		t.Fatal("a one-character change must not verify")
	}
}

func TestGatewayKind(t *testing.T) {
	defer spectest.Guard(t)
	kind, _, _, err := tenancy.ParseKey(tenancy.GenerateKey("gk").Plaintext)
	spectest.Must(t, err)
	if kind != "gk" {
		t.Fatalf("kind = %q", kind)
	}
}

func TestMalformedKeysAreRejected(t *testing.T) {
	for _, bad := range []string{"", "ak_", "ak_1234abcd", "xx_1234abcd_secret", "ak_zzzzzzzz_secret", "ak_1234abcd_"} {
		t.Run(bad, func(t *testing.T) {
			_, _, _, err := tenancy.ParseKey(bad)
			spectest.SkipIfNotBuilt(t, err)
			if err == nil {
				t.Fatalf("ParseKey(%q) must fail", bad)
			}
		})
	}
}

// ── Secrets ──────────────────────────────────────────────────────────────

func newBox(t *testing.T) *tenancy.SecretBox {
	t.Helper()
	master := make([]byte, 32)
	for i := range master {
		master[i] = byte(i)
	}
	box, err := tenancy.NewSecretBox(master)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func TestSecretRoundtripAndNonce(t *testing.T) {
	box, tenant := newBox(t), uuid.New()
	a, err := box.Encrypt(tenant, "sk-live-123")
	spectest.Must(t, err)
	b, err := box.Encrypt(tenant, "sk-live-123")
	spectest.Must(t, err)
	if bytes.Equal(a, b) {
		t.Fatal("the same plaintext must not give the same ciphertext")
	}
	if bytes.Contains(a, []byte("sk-live-123")) {
		t.Fatal("ciphertext contains the plaintext")
	}
	got, err := box.Decrypt(tenant, a)
	spectest.Must(t, err)
	if got != "sk-live-123" {
		t.Fatalf("decrypted %q", got)
	}
}

func TestSecretIsBoundToItsTenant(t *testing.T) {
	box := newBox(t)
	blob, err := box.Encrypt(uuid.New(), "sk-live-123")
	spectest.Must(t, err)
	if _, err := box.Decrypt(uuid.New(), blob); err == nil {
		t.Fatal("another tenant must not decrypt it")
	}
}

func TestTamperedSecretFails(t *testing.T) {
	box, tenant := newBox(t), uuid.New()
	blob, err := box.Encrypt(tenant, "sk-live-123")
	spectest.Must(t, err)
	blob[len(blob)-1] ^= 1
	if _, err := box.Decrypt(tenant, blob); err == nil {
		t.Fatal("a tampered ciphertext must not decrypt")
	}
}

// ── Isolation at the API ─────────────────────────────────────────────────

type world struct {
	pool    *pgxpool.Pool
	handler http.Handler
}

func newWorld(t *testing.T) *world {
	pool := dbtest.Fresh(t)
	return &world{pool: pool, handler: api.New(pool)}
}

// tenantWithKey creates a tenant with one API key and one experiment.
func (w *world) tenantWithKey(t *testing.T, slug, role string, revoked bool) (key string, experimentID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	var tenantID, taskSetID uuid.UUID
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.pool.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ($1, $1) RETURNING id`, slug).Scan(&tenantID))
	k := tenancy.GenerateKey("ak")
	var revokedAt *time.Time
	if revoked {
		now := time.Now()
		revokedAt = &now
	}
	_, err := w.pool.Exec(ctx, `INSERT INTO api_keys (tenant_id, name, prefix, key_hash, role, revoked_at)
		VALUES ($1, 'k', $2, $3, $4, $5)`, tenantID, k.Prefix, k.KeyHash, role, revokedAt)
	must(err)
	must(w.pool.QueryRow(ctx, `INSERT INTO task_sets (tenant_id, name, version) VALUES ($1, 'ts', 'v1') RETURNING id`,
		tenantID).Scan(&taskSetID))
	must(w.pool.QueryRow(ctx, `INSERT INTO experiments (tenant_id, name, spec, spec_hash, task_set_id)
		VALUES ($1, $2, '{}', 'h', $3) RETURNING id`, tenantID, slug+"-exp", taskSetID).Scan(&experimentID))
	return k.Plaintext, experimentID
}

func (w *world) do(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp := httptest.NewRecorder()
	w.handler.ServeHTTP(resp, req)
	spectest.SkipIf501(t, resp)
	return resp
}

func TestRequestsWithoutAValidKeyAre401(t *testing.T) {
	defer spectest.Guard(t)
	w := newWorld(t)
	w.tenantWithKey(t, "a", "member", false)
	revokedKey, _ := w.tenantWithKey(t, "r", "member", true)
	gatewayKey := tenancy.GenerateKey("gk").Plaintext

	bodies := map[string]bool{}
	for _, key := range []string{"", "nonsense", "ak_00000000_" + strings.Repeat("x", 43), revokedKey, gatewayKey} {
		resp := w.do(t, "GET", "/experiments", key, nil)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("key %q: status %d", key, resp.Code)
		}
		bodies[resp.Body.String()] = true
	}
	if len(bodies) != 1 {
		t.Fatalf("every auth failure must look the same, got %d bodies", len(bodies))
	}
}

func TestTenantsNeverSeeEachOther(t *testing.T) {
	defer spectest.Guard(t)
	w := newWorld(t)
	keyA, expA := w.tenantWithKey(t, "a", "member", false)
	_, expB := w.tenantWithKey(t, "b", "member", false)

	resp := w.do(t, "GET", "/experiments", keyA, nil)
	var listed []struct {
		ID uuid.UUID `json:"id"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &listed); err != nil {
		t.Fatalf("GET /experiments: %v (%s)", err, resp.Body)
	}
	if len(listed) != 1 || listed[0].ID != expA {
		t.Fatalf("listed %v, want only %s", listed, expA)
	}
	if code := w.do(t, "GET", "/experiments/"+expA.String(), keyA, nil).Code; code != http.StatusOK {
		t.Fatalf("own experiment: %d", code)
	}
	if code := w.do(t, "GET", "/experiments/"+expB.String(), keyA, nil).Code; code != http.StatusNotFound {
		t.Fatalf("another tenant's experiment: %d, want 404", code)
	}
}

func TestViewersCannotSubmit(t *testing.T) {
	defer spectest.Guard(t)
	w := newWorld(t)
	viewerKey, _ := w.tenantWithKey(t, "v", "viewer", false)
	resp := w.do(t, "POST", "/experiments", viewerKey, map[string]any{"spec": map[string]any{}, "tasks": []any{}})
	if resp.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.Code)
	}
}
