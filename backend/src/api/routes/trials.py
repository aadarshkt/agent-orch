import uuid
from typing import List, Optional

from fastapi import APIRouter, Depends, Request
from sqlalchemy.orm import Session

from src.api.schemas import GradeOut, LlmCallOut, TrialOut
from src.db.session import get_db
from src.tenancy.auth import require_principal
from src.tenancy.principal import Principal

router = APIRouter()


@router.get("/{trial_id}", response_model=TrialOut)
def get_trial(trial_id: uuid.UUID, principal: Principal = Depends(require_principal),
              db: Session = Depends(get_db)):
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 3")


@router.get("/{trial_id}/llm-calls", response_model=List[LlmCallOut])
def list_llm_calls(trial_id: uuid.UUID, principal: Principal = Depends(require_principal),
                   db: Session = Depends(get_db)):
    """In seq order: this is the agent's trajectory as the model saw it."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 5")


@router.get("/{trial_id}/grades", response_model=List[GradeOut])
def list_grades(trial_id: uuid.UUID, principal: Principal = Depends(require_principal),
                db: Session = Depends(get_db)):
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 6")


@router.get("/{trial_id}/events")
async def stream_events(trial_id: uuid.UUID, request: Request,
                        last_event_id: Optional[int] = None,
                        principal: Principal = Depends(require_principal)):
    """SSE: replay trial_events after `last_event_id` (or the Last-Event-ID
    header), then tail until the trial finishes. The old events route in git
    history (src/api/routes/events.py at 83eaec1) has a working version of
    the replay-then-tail loop; adapt it to trial ids and tenant checks."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 5")
