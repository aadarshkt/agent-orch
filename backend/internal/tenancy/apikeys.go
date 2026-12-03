package tenancy

// API keys and per-trial gateway keys share one format and one hashing
// scheme.
//
//	<kind>_<prefix>_<secret>        e.g. ak_3f9c2a1b_Zk...   (kind: ak = API, gk = gateway)
//
//   - prefix: 8 random hex chars, stored in plaintext and unique, so a lookup
//     is one indexed read instead of hashing against every row.
//   - secret: at least 32 random bytes, URL-safe base64. Only its hash is
//     stored.
//
// BUILD_GUIDE step 1.

import "github.com/aadarshkt/agent-orch/backend/internal/todo"

type NewKey struct {
	Plaintext string // shown to the user once, never stored
	Prefix    string
	KeyHash   string
}

// GenerateKey returns a fresh key of kind ("ak" or "gk").
//
// Hints: crypto/rand.Read, encoding/hex, base64.RawURLEncoding. For the
// hash, the secret is high-entropy random data, so a fast keyed hash
// (HMAC-SHA256 from crypto/hmac, with a server-side pepper from the
// environment) is the right tool; a slow password hash (bcrypt/argon2)
// would put ~100ms on every API request and buys nothing against a 256-bit
// secret. Think about why.
func GenerateKey(kind string) NewKey {
	panic(todo.Step(1))
}

// ParseKey splits a presented key into (kind, prefix, secret). Anything
// malformed is an error.
func ParseKey(plaintext string) (kind, prefix, secret string, err error) {
	return "", "", "", todo.Step(1)
}

// VerifyKey reports whether plaintext matches keyHash. It must compare in
// constant time (crypto/hmac.Equal, or crypto/subtle).
func VerifyKey(plaintext, keyHash string) bool {
	panic(todo.Step(1))
}
