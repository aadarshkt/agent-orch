"""
API keys and per-trial gateway keys share one format and one hashing scheme.

    <kind>_<prefix>_<secret>        e.g. ak_3f9c2a1b_Zk...   (kind: ak = API, gk = gateway)

- `prefix`: 8 random hex chars, stored in plaintext and unique, so a lookup is
  one indexed read instead of hashing against every row.
- `secret`: at least 32 random bytes, url-safe base64. Only its hash is stored.

Milestone 1 in docs/BUILD_GUIDE.md.
"""
from dataclasses import dataclass


@dataclass(frozen=True)
class NewKey:
    plaintext: str   # shown to the user once, never stored
    prefix: str
    key_hash: str


def generate_key(kind: str) -> NewKey:
    """A fresh key of `kind` ("ak" or "gk").

    Hints: `secrets.token_hex`, `secrets.token_urlsafe`. For the hash, the
    secret is high-entropy random data, so a fast keyed hash (HMAC-SHA256 with
    a server-side pepper from the environment) is the right tool; a slow
    password hash (bcrypt/argon2) would put ~100ms on every API request and
    buys nothing against a 256-bit secret. Think about why.
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 1")


def parse_key(plaintext: str) -> tuple:
    """(kind, prefix, secret) from a presented key; ValueError if malformed."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 1")


def verify_key(plaintext: str, key_hash: str) -> bool:
    """Whether `plaintext` matches `key_hash`. Must compare in constant time."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 1")
