package tenancy

// Tenant secrets, encrypted at rest.
//
// A provider API key in the database must be useless to someone who dumps
// the table, and one tenant's ciphertext must not decrypt as another
// tenant's secret if rows are swapped. BUILD_GUIDE step 13.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
)

// MasterKeyEnv names the environment variable holding the base64 master
// key.
const MasterKeyEnv = "SECRETS_MASTER_KEY"

// The stored layout is version || nonce || ciphertext-with-tag. The version
// byte says how the rest was made: today 1 = AES-256-GCM under the master
// key. When the master key moves to a KMS (envelope encryption: a data key
// per secret, wrapped by the KMS), that becomes version 2 with the wrapped
// key in the layout, and version 1 blobs still decrypt.
const (
	secretVersion1 = 1
	nonceSize      = 12
)

// ErrSecretNotFound is returned for a secret the tenant doesn't have.
var ErrSecretNotFound = errors.New("secret not found")

// SecretBox encrypts tenant secrets with a master key from the environment.
//
// AES-256-GCM is authenticated encryption: a changed byte anywhere makes
// decryption fail instead of returning garbage. The nonce must never repeat
// under one key (a repeat leaks the XOR of two plaintexts and lets an
// attacker forge tags), so each encryption draws 12 fresh random bytes and
// stores them in front of the ciphertext. The tenant id is the additional
// authenticated data: it isn't stored or encrypted, but the tag covers it,
// so a ciphertext copied into another tenant's row fails to decrypt there.
type SecretBox struct {
	key []byte
}

func NewSecretBox(masterKey []byte) (*SecretBox, error) {
	if len(masterKey) != 32 {
		return nil, errors.New("master key must be 32 bytes")
	}
	return &SecretBox{key: append([]byte(nil), masterKey...)}, nil
}

// SecretBoxFromEnv builds a box from SECRETS_MASTER_KEY (32 bytes,
// base64).
func SecretBoxFromEnv() (*SecretBox, error) {
	raw := os.Getenv(MasterKeyEnv)
	if raw == "" {
		return nil, fmt.Errorf("%s is not set; generate one with `openssl rand -base64 32`", MasterKeyEnv)
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid base64: %w", MasterKeyEnv, err)
	}
	return NewSecretBox(key)
}

func (b *SecretBox) gcm() (cipher.AEAD, error) {
	block, err := aes.NewCipher(b.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (b *SecretBox) Encrypt(tenantID uuid.UUID, plaintext string) ([]byte, error) {
	aead, err := b.gcm()
	if err != nil {
		return nil, err
	}
	out := make([]byte, 1+nonceSize, 1+nonceSize+len(plaintext)+aead.Overhead())
	out[0] = secretVersion1
	if _, err := rand.Read(out[1 : 1+nonceSize]); err != nil {
		return nil, err
	}
	return aead.Seal(out, out[1:1+nonceSize], []byte(plaintext), tenantID[:]), nil
}

// Decrypt returns an error when the ciphertext is corrupt or not this
// tenant's.
func (b *SecretBox) Decrypt(tenantID uuid.UUID, ciphertext []byte) (string, error) {
	if len(ciphertext) < 1+nonceSize {
		return "", errors.New("secret is too short to be a ciphertext")
	}
	if ciphertext[0] != secretVersion1 {
		return "", fmt.Errorf("unknown secret format version %d", ciphertext[0])
	}
	aead, err := b.gcm()
	if err != nil {
		return "", err
	}
	plain, err := aead.Open(nil, ciphertext[1:1+nonceSize], ciphertext[1+nonceSize:], tenantID[:])
	if err != nil {
		// Deliberately vague: wrong tenant, wrong key and tampering all
		// look the same.
		return "", errors.New("secret failed to decrypt (wrong tenant or key, or corrupted)")
	}
	return string(plain), nil
}

// PutSecret stores (or replaces) a tenant secret, encrypted.
func PutSecret(ctx context.Context, q db.DBTX, box *SecretBox, tenantID uuid.UUID, name, value string) error {
	blob, err := box.Encrypt(tenantID, value)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO secrets (tenant_id, name, ciphertext) VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id, name) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, updated_at = now()`,
		tenantID, name, blob)
	return err
}

// GetSecrets decrypts the named secrets a tenant has; missing names are
// left out of the map.
func GetSecrets(ctx context.Context, q db.DBTX, box *SecretBox, tenantID uuid.UUID, names []string) (map[string]string, error) {
	rows, err := q.Query(ctx, `SELECT name, ciphertext FROM secrets WHERE tenant_id = $1 AND name = ANY($2)`,
		tenantID, names)
	if err != nil {
		return nil, err
	}
	type row struct {
		Name       string
		Ciphertext []byte
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(found))
	for _, r := range found {
		value, err := box.Decrypt(tenantID, r.Ciphertext)
		if err != nil {
			return nil, fmt.Errorf("secret %s: %w", r.Name, err)
		}
		out[r.Name] = value
	}
	return out, nil
}
