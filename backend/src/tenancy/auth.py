"""
Request authentication. Every API route except /health depends on
`require_principal`; nothing reads tenant data without a Principal.

Milestone 1 in docs/BUILD_GUIDE.md.
"""
from fastapi import Depends, Request
from sqlalchemy.orm import Session

from src.db.session import get_db
from src.tenancy.principal import Principal


def require_principal(request: Request, db: Session = Depends(get_db)) -> Principal:
    """The Principal for `Authorization: Bearer ak_...`, or HTTP 401.

    Rules:
    - missing, malformed, unknown, revoked or wrong-secret keys all return the
      same 401 body, so a caller can't tell which check failed;
    - a gateway key (gk_) is never accepted here;
    - update `last_used_at`, but not on every request (think about write
      amplification at 1000 req/s: once a minute per key is plenty).
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 1")


def require_role(role: str):
    """Dependency factory: 403 unless the principal has at least `role`."""

    def check(principal: Principal = Depends(require_principal)) -> Principal:
        raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 1")

    return check
