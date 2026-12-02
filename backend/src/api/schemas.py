"""API response shapes. The frontend (src/lib/api.ts) and CLI mirror these."""
import uuid
from datetime import datetime
from typing import Any, Dict, List, Optional

from pydantic import BaseModel, ConfigDict


class Out(BaseModel):
    model_config = ConfigDict(from_attributes=True)


class SubmitExperimentRequest(BaseModel):
    """The experiment YAML plus its tasks, already loaded by the CLI.

    The CLI reads task files locally (they may live in the user's repo), so
    the API never touches the client's filesystem.
    """
    spec: Dict[str, Any]
    tasks: List[Dict[str, Any]]


class StatusCounts(BaseModel):
    queued: int = 0
    leased: int = 0
    running: int = 0
    succeeded: int = 0
    failed: int = 0
    cancelled: int = 0


class ExperimentOut(Out):
    id: uuid.UUID
    name: str
    status: str
    created_at: datetime
    finished_at: Optional[datetime] = None
    counts: StatusCounts = StatusCounts()
    cost_usd: float = 0


class MatrixCell(BaseModel):
    """Results for one (agent, model) on one task, aggregated over seeds."""
    task: str
    agent: str
    model: str
    trials: int
    passed: int
    infra_failed: int
    mean_cost_usd: float
    trial_ids: List[uuid.UUID]


class ExperimentDetail(ExperimentOut):
    spec: Dict[str, Any]
    matrix: List[MatrixCell] = []


class TrialOut(Out):
    id: uuid.UUID
    experiment_id: uuid.UUID
    agent_name: str
    model: str
    seed: int
    status: str
    failure_kind: Optional[str] = None
    error: Optional[str] = None
    exit_code: Optional[int] = None
    attempts: int
    queued_at: datetime
    started_at: Optional[datetime] = None
    finished_at: Optional[datetime] = None
    cost_usd: float = 0
    input_tokens: int = 0
    output_tokens: int = 0
    llm_calls: int = 0
    score: Optional[float] = None


class LlmCallOut(Out):
    seq: int
    provider: str
    model: str
    started_at: datetime
    duration_ms: int
    status_code: int
    input_tokens: int
    output_tokens: int
    cost_usd: float
    stop_reason: Optional[str] = None
    tool_calls: List[Dict[str, Any]] = []
    error: Optional[str] = None


class GradeOut(Out):
    grader: str
    passed: Optional[bool] = None
    score: Optional[float] = None
    details: Dict[str, Any] = {}


class RunnerOut(Out):
    id: str
    host: str
    version: str
    capacity: int
    running: int
    last_heartbeat_at: datetime
    healthy: bool = True


class FleetOut(BaseModel):
    runners: List[RunnerOut]
    counts: StatusCounts
