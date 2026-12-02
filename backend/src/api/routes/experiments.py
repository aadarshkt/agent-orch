import uuid
from typing import List

from fastapi import APIRouter, Depends
from sqlalchemy.orm import Session

from src.api.schemas import ExperimentDetail, ExperimentOut, SubmitExperimentRequest
from src.db.session import get_db
from src.tenancy.auth import require_principal, require_role
from src.tenancy.principal import Principal

router = APIRouter()


@router.post("", response_model=ExperimentOut, status_code=201)
def submit(
    req: SubmitExperimentRequest,
    principal: Principal = Depends(require_role("member")),
    db: Session = Depends(get_db),
):
    """Validate (422 with the loader's messages), then submit_experiment()."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")


@router.get("", response_model=List[ExperimentOut])
def list_experiments(principal: Principal = Depends(require_principal), db: Session = Depends(get_db)):
    """Newest first, with status counts. One grouped query, not one per row."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")


@router.get("/{experiment_id}", response_model=ExperimentDetail)
def get_experiment(
    experiment_id: uuid.UUID,
    principal: Principal = Depends(require_principal),
    db: Session = Depends(get_db),
):
    """404 (not 403) for another tenant's experiment: don't confirm it exists."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")


@router.post("/{experiment_id}/cancel", status_code=202)
def cancel(
    experiment_id: uuid.UUID,
    principal: Principal = Depends(require_role("member")),
    db: Session = Depends(get_db),
):
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")
