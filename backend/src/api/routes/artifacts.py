"""
Artifacts API — the files a run's nodes handed off, served from the artifact store.
"""
import mimetypes
from urllib.parse import quote

from fastapi import APIRouter, Depends, HTTPException
from fastapi.responses import RedirectResponse, Response
from sqlalchemy.orm import Session

from src.db.models import WorkflowExecutionModel
from src.db.session import get_db
from src.storage.artifact_store import ArtifactNotFound, api_path, get_artifact_store

router = APIRouter()


def _require_run(thread_id: str, db: Session) -> None:
    exists = (
        db.query(WorkflowExecutionModel.id)
        .filter(WorkflowExecutionModel.thread_id == thread_id)
        .first()
    )
    if not exists:
        raise HTTPException(status_code=404, detail=f"Execution for thread '{thread_id}' not found.")


@router.get("/{thread_id}/artifacts")
def list_run_artifacts(thread_id: str, db: Session = Depends(get_db)):
    """Every artifact the run's nodes have stored, with a download URL each."""
    _require_run(thread_id, db)
    try:
        items = get_artifact_store().list_artifacts(thread_id)
    except ValueError as e:
        raise HTTPException(status_code=400, detail=str(e))
    return [
        {**item, "url": api_path(thread_id, item["node_id"], item["filename"])}
        for item in items
    ]


#: Extensions the monitor can show as text. Served as text/plain when viewed
#: inline, so the browser never renders an artifact as a page.
TEXT_EXTENSIONS = (".md", ".patch", ".diff", ".json", ".log", ".txt", ".yaml", ".yml", ".py", ".sh")


@router.get("/{thread_id}/artifacts/{node_id}/{filename}")
def download_run_artifact(
    thread_id: str,
    node_id: str,
    filename: str,
    inline: bool = False,
    db: Session = Depends(get_db),
):
    """The artifact's bytes, or a redirect to a presigned URL when stored in S3.

    `inline=1` returns the bytes directly as text for the run monitor to show,
    even from S3, instead of an attachment download.
    """
    _require_run(thread_id, db)
    store = get_artifact_store()
    try:
        if inline:
            content = store.download(thread_id, node_id, filename)
            return Response(
                content,
                media_type="text/plain; charset=utf-8",
                headers={"Content-Disposition": "inline", "X-Content-Type-Options": "nosniff"},
            )
        if store.redirect_downloads:
            if not store.exists(thread_id, node_id, filename):
                raise ArtifactNotFound(filename)
            return RedirectResponse(store.get_url(thread_id, node_id, filename), status_code=307)
        content = store.download(thread_id, node_id, filename)
    except ValueError as e:
        raise HTTPException(status_code=400, detail=str(e))
    except ArtifactNotFound:
        raise HTTPException(
            status_code=404, detail=f"Artifact '{node_id}/{filename}' not found for this run."
        )

    media_type = mimetypes.guess_type(filename)[0] or "application/octet-stream"
    return Response(
        content,
        media_type=media_type,
        # RFC 5987 form, so a filename can't break out of the header.
        headers={"Content-Disposition": f"attachment; filename*=UTF-8''{quote(filename)}"},
    )
