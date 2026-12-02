import uuid
from dataclasses import dataclass
from typing import Optional

ROLES = ("viewer", "member", "owner")


@dataclass(frozen=True)
class Principal:
    """Who is making a request. Every tenant-scoped query filters on tenant_id."""
    tenant_id: uuid.UUID
    key_id: uuid.UUID
    role: str
    user_id: Optional[uuid.UUID] = None

    def can(self, role: str) -> bool:
        """Whether this principal has at least `role` (viewer < member < owner)."""
        return ROLES.index(self.role) >= ROLES.index(role)
