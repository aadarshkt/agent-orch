package tenancy

// API keys and per-trial gateway keys share one format and one hashing
// scheme.
//
//	<kind>_<prefix>_<secret>        e.g. ak_3f9c2a1b_Zk...   (kind: ak = API, gk = gateway)
//
//   - prefix: 8 random hex chars, stored in plaintext and unique, so a lookup
//     is one indexed read instead of hashing against every row.
//   - secret: 32 random bytes, URL-safe base64 (43 chars). Only its hash is
//     stored.
//
// The hash is HMAC-SHA256 keyed with a server-side pepper (API_KEY_PEPPER).
// The secret is 256 bits of randomness, so nobody can guess it, and a slow
// password hash (bcrypt/argon2) would only add ~100ms to every request: slow
// hashes exist to protect low-entropy passwords against offline guessing.
// The pepper means a dump of the api_keys table alone isn't enough to check
// a candidate key offline.
//
// The HMAC covers the whole plaintext (kind and prefix too), so a hash
// can't be replayed under another prefix or kind.
//
// BUILD_GUIDE step 1.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// PepperEnv names the environment variable holding the key-hash pepper.
const PepperEnv = "API_KEY_PEPPER"

// KeyKinds are the kinds of key this scheme issues.
var KeyKinds = []string{"ak", "gk"}

const (
	prefixLen    = 8  // hex chars
	secretBytes  = 32 // random bytes before encoding
	minSecretLen = 32 // chars, as presented
)

type NewKey struct {
	Plaintext string // shown to the user once, never stored
	Prefix    string
	KeyHash   string
}

// RequirePepper returns an error when API_KEY_PEPPER is unset. Every
// process that issues or checks keys calls it at startup, so a missing
// pepper stops the process instead of silently hashing with a default.
func RequirePepper() error {
	if os.Getenv(PepperEnv) == "" {
		return fmt.Errorf("%s is not set; generate one with `openssl rand -base64 32` and add it to backend/.env", PepperEnv)
	}
	return nil
}

func pepper() []byte {
	p := os.Getenv(PepperEnv)
	if p == "" {
		// Startup checks (RequirePepper) make this unreachable in the
		// binaries; refusing beats hashing with an empty key.
		panic(PepperEnv + " is not set")
	}
	return []byte(p)
}

// GenerateKey returns a fresh key of kind ("ak" or "gk").
func GenerateKey(kind string) NewKey {
	if !validKind(kind) {
		panic(fmt.Sprintf("unknown key kind %q", kind))
	}
	prefixRaw := make([]byte, prefixLen/2)
	secretRaw := make([]byte, secretBytes)
	// crypto/rand.Read never fails on supported platforms (Go 1.24+ it
	// panics internally rather than return an error).
	_, _ = rand.Read(prefixRaw)
	_, _ = rand.Read(secretRaw)
	prefix := hex.EncodeToString(prefixRaw)
	plaintext := kind + "_" + prefix + "_" + base64.RawURLEncoding.EncodeToString(secretRaw)
	return NewKey{Plaintext: plaintext, Prefix: prefix, KeyHash: hashKey(plaintext)}
}

var errMalformedKey = errors.New("malformed key")

// ParseKey splits a presented key into (kind, prefix, secret). Anything
// malformed is an error.
func ParseKey(plaintext string) (kind, prefix, secret string, err error) {
	// SplitN: the secret's base64 alphabet includes "_" itself.
	parts := strings.SplitN(plaintext, "_", 3)
	if len(parts) != 3 {
		return "", "", "", errMalformedKey
	}
	kind, prefix, secret = parts[0], parts[1], parts[2]
	if !validKind(kind) || !validPrefix(prefix) || !validSecret(secret) {
		return "", "", "", errMalformedKey
	}
	return kind, prefix, secret, nil
}

// VerifyKey reports whether plaintext matches keyHash, comparing in
// constant time: `==` stops at the first differing byte, so its timing
// tells an attacker how much of a guess was right.
func VerifyKey(plaintext, keyHash string) bool {
	if _, _, _, err := ParseKey(plaintext); err != nil {
		return false
	}
	want, err := hex.DecodeString(keyHash)
	if err != nil {
		return false
	}
	got, _ := hex.DecodeString(hashKey(plaintext))
	return hmac.Equal(got, want)
}

func hashKey(plaintext string) string {
	mac := hmac.New(sha256.New, pepper())
	mac.Write([]byte(plaintext))
	return hex.EncodeToString(mac.Sum(nil))
}

func validKind(kind string) bool {
	for _, k := range KeyKinds {
		if k == kind {
			return true
		}
	}
	return false
}

func validPrefix(prefix string) bool {
	if len(prefix) != prefixLen {
		return false
	}
	for _, c := range prefix {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validSecret(secret string) bool {
	if len(secret) < minSecretLen || len(secret) > 128 {
		return false
	}
	for _, c := range secret {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
