package tenancy

// Tenant secrets, encrypted at rest.
//
// A provider API key in the database must be useless to someone who dumps
// the table, and one tenant's ciphertext must not decrypt as another
// tenant's secret if rows are swapped. BUILD_GUIDE step 13.

import (
	"errors"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// SecretBox encrypts tenant secrets with a master key from the environment.
//
// Hints: AES-256-GCM (crypto/aes, then cipher.NewGCM), a fresh 12-byte nonce
// per encryption stored in front of the ciphertext, and the tenant id as
// additional data, so decrypting under the wrong tenant fails. Later the
// master key moves to a KMS (envelope encryption); keep that in mind for how
// you lay out the stored bytes (a version byte up front helps).
type SecretBox struct {
	key []byte
}

func NewSecretBox(masterKey []byte) (*SecretBox, error) {
	if len(masterKey) != 32 {
		return nil, errors.New("master key must be 32 bytes")
	}
	return &SecretBox{key: append([]byte(nil), masterKey...)}, nil
}

func (b *SecretBox) Encrypt(tenantID uuid.UUID, plaintext string) ([]byte, error) {
	return nil, todo.Step(13)
}

// Decrypt returns an error when the ciphertext is corrupt or not this
// tenant's.
func (b *SecretBox) Decrypt(tenantID uuid.UUID, ciphertext []byte) (string, error) {
	return "", todo.Step(13)
}
