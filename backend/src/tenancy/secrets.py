"""
Tenant secrets, encrypted at rest.

A provider API key in the database must be useless to someone who dumps the
table, and one tenant's ciphertext must not decrypt as another tenant's
secret if rows are swapped. Milestone 1 in docs/BUILD_GUIDE.md.
"""
import uuid


class SecretBox:
    """Encrypts tenant secrets with a master key from the environment.

    Hints: AES-256-GCM from `cryptography` (`AESGCM`), a fresh 12-byte nonce
    per encryption stored in front of the ciphertext, and the tenant id as
    associated data, so decrypting under the wrong tenant fails. Later the
    master key moves to a KMS (envelope encryption); keep that in mind for
    how you lay out the stored bytes (a version byte up front helps).
    """

    def __init__(self, master_key: bytes):
        if len(master_key) != 32:
            raise ValueError("master key must be 32 bytes")
        self._key = master_key

    def encrypt(self, tenant_id: uuid.UUID, plaintext: str) -> bytes:
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 1")

    def decrypt(self, tenant_id: uuid.UUID, ciphertext: bytes) -> str:
        """Raises ValueError when the ciphertext is corrupt or not this tenant's."""
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 1")
