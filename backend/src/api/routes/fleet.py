from fastapi import APIRouter, Depends
from sqlalchemy.orm import Session

from src.api.schemas import FleetOut
from src.db.session import get_db
from src.tenancy.auth import require_principal
from src.tenancy.principal import Principal

router = APIRouter()


@router.get("", response_model=FleetOut)
def fleet(principal: Principal = Depends(require_principal), db: Session = Depends(get_db)):
    """Runners (healthy = heartbeat within 3 intervals) and the caller's
    tenant-wide trial counts. Runners are shared infrastructure: show
    capacity, never other tenants' trial details. Milestone 4."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 4")
