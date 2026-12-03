package tenancy

import (
	"errors"
	"strings"
	"testing"
)

func TestKeyWithUnderscoresInTheSecretParses(t *testing.T) {
	t.Setenv(PepperEnv, "p")
	for range 200 { // base64url secrets contain "_" often enough
		key := GenerateKey("ak")
		if _, _, secret, err := ParseKey(key.Plaintext); err != nil || len(secret) != 43 {
			t.Fatalf("ParseKey(%q) = %q, %v", key.Plaintext, secret, err)
		}
	}
}

func TestPepperChangesTheHash(t *testing.T) {
	t.Setenv(PepperEnv, "one")
	key := GenerateKey("ak")
	t.Setenv(PepperEnv, "two")
	if VerifyKey(key.Plaintext, key.KeyHash) {
		t.Fatal("a key hashed under another pepper must not verify")
	}
}

func TestHashBindsKindAndPrefix(t *testing.T) {
	t.Setenv(PepperEnv, "p")
	key := GenerateKey("ak")
	asGateway := "gk" + strings.TrimPrefix(key.Plaintext, "ak")
	if VerifyKey(asGateway, key.KeyHash) {
		t.Fatal("the same secret under another kind must not verify")
	}
}

func TestRequirePepper(t *testing.T) {
	t.Setenv(PepperEnv, "")
	if RequirePepper() == nil {
		t.Fatal("a missing pepper must be an error")
	}
}

func TestAuthorize(t *testing.T) {
	member := Principal{Role: "member"}
	if err := Authorize(member, "member"); err != nil {
		t.Fatal(err)
	}
	if err := Authorize(member, "owner"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v", err)
	}
	if err := Authorize(Principal{Role: "bogus"}, "viewer"); !errors.Is(err, ErrForbidden) {
		t.Fatal("an unknown role grants nothing")
	}
}

func TestAuthenticateRejectsBeforeTouchingTheDatabase(t *testing.T) {
	t.Setenv(PepperEnv, "p")
	gk := GenerateKey("gk").Plaintext
	for _, header := range []string{"", "Basic abc", "Bearer", "Bearer nonsense", "Bearer " + gk} {
		// A nil DBTX would panic if it were used.
		if _, err := Authenticate(t.Context(), nil, header); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("%q: err = %v", header, err)
		}
	}
}
