"""
Artifact store — durable home for the files a node hands off.

Artifacts are addressed by (thread_id, node_id, filename). Locally they live in
<WORKSPACE_ROOT>/artifacts/<thread_id>/<node_id>/<filename>; with S3_BUCKET set
they go to s3://<bucket>/<thread_id>/<node_id>/<filename> instead, so the API
and any number of workers can share them without sharing a disk.

S3 settings come from the usual boto3 sources (AWS_* env vars, profile,
instance role). S3_ENDPOINT_URL points it at an S3-compatible server such as
MinIO.
"""
import os
import tempfile
from abc import ABC, abstractmethod
from datetime import datetime, timezone
from typing import Dict, List, Optional
from urllib.parse import quote


class ArtifactNotFound(FileNotFoundError):
    pass


def _check_part(name: str, value: str) -> str:
    """Reject anything that could step outside its directory or key prefix."""
    if not value or value in (".", "..") or "/" in value or "\\" in value or "\x00" in value:
        raise ValueError(f"Invalid artifact {name}: {value!r}")
    return value


def _check_key(thread_id: str, node_id: str, filename: str) -> None:
    _check_part("thread_id", thread_id)
    _check_part("node_id", node_id)
    _check_part("filename", filename)


def api_path(thread_id: str, node_id: str, filename: str) -> str:
    """The API route that serves an artifact."""
    return "/workflows/{}/artifacts/{}/{}".format(
        quote(thread_id, safe=""), quote(node_id, safe=""), quote(filename, safe="")
    )


class BaseArtifactStore(ABC):
    #: Whether the API should redirect downloads to get_url() instead of
    #: streaming the bytes itself.
    redirect_downloads = False

    @abstractmethod
    def upload(self, thread_id: str, node_id: str, filename: str, content: bytes) -> str:
        """Store an artifact, replacing any with the same name; returns its URL."""

    @abstractmethod
    def download(self, thread_id: str, node_id: str, filename: str) -> bytes:
        """Return an artifact's bytes, or raise ArtifactNotFound."""

    @abstractmethod
    def list_artifacts(self, thread_id: str, node_id: Optional[str] = None) -> List[Dict]:
        """Artifacts for a run (optionally one node), sorted by node then filename.

        Each entry: {thread_id, node_id, filename, size, last_modified}.
        """

    @abstractmethod
    def get_url(self, thread_id: str, node_id: str, filename: str) -> str:
        """A URL a client can fetch the artifact from."""


class LocalArtifactStore(BaseArtifactStore):
    def __init__(self, root: Optional[str] = None):
        workspace_root = os.getenv("WORKSPACE_ROOT", tempfile.gettempdir())
        self.root = root or os.path.join(workspace_root, "artifacts")

    def _path(self, thread_id: str, node_id: str, filename: str) -> str:
        _check_key(thread_id, node_id, filename)
        return os.path.join(self.root, thread_id, node_id, filename)

    def upload(self, thread_id, node_id, filename, content):
        path = self._path(thread_id, node_id, filename)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        # Write then rename, so a reader never sees a half-written file.
        tmp = f"{path}.tmp-{os.getpid()}"
        with open(tmp, "wb") as f:
            f.write(content)
        os.replace(tmp, path)
        return self.get_url(thread_id, node_id, filename)

    def download(self, thread_id, node_id, filename):
        path = self._path(thread_id, node_id, filename)
        try:
            with open(path, "rb") as f:
                return f.read()
        except FileNotFoundError:
            raise ArtifactNotFound(f"{thread_id}/{node_id}/{filename}") from None

    def list_artifacts(self, thread_id, node_id=None):
        _check_part("thread_id", thread_id)
        run_dir = os.path.join(self.root, thread_id)
        if node_id is not None:
            nodes = [_check_part("node_id", node_id)]
        elif os.path.isdir(run_dir):
            nodes = sorted(os.listdir(run_dir))
        else:
            nodes = []

        items = []
        for node in nodes:
            node_dir = os.path.join(run_dir, node)
            if not os.path.isdir(node_dir):
                continue
            for filename in sorted(os.listdir(node_dir)):
                path = os.path.join(node_dir, filename)
                if not os.path.isfile(path) or ".tmp-" in filename:
                    continue
                stat = os.stat(path)
                items.append({
                    "thread_id": thread_id,
                    "node_id": node,
                    "filename": filename,
                    "size": stat.st_size,
                    "last_modified": datetime.fromtimestamp(stat.st_mtime, timezone.utc).isoformat(),
                })
        return items

    def get_url(self, thread_id, node_id, filename):
        _check_key(thread_id, node_id, filename)
        return api_path(thread_id, node_id, filename)


class S3ArtifactStore(BaseArtifactStore):
    redirect_downloads = True

    def __init__(self, bucket: str, client=None, url_expiry_seconds: int = 3600):
        if client is None:
            import boto3

            client = boto3.client("s3", endpoint_url=os.getenv("S3_ENDPOINT_URL") or None)
        self.bucket = bucket
        self.client = client
        self.url_expiry_seconds = url_expiry_seconds

    @staticmethod
    def _key(thread_id: str, node_id: str, filename: str) -> str:
        _check_key(thread_id, node_id, filename)
        return f"{thread_id}/{node_id}/{filename}"

    def upload(self, thread_id, node_id, filename, content):
        self.client.put_object(
            Bucket=self.bucket, Key=self._key(thread_id, node_id, filename), Body=content
        )
        return f"s3://{self.bucket}/{self._key(thread_id, node_id, filename)}"

    def download(self, thread_id, node_id, filename):
        key = self._key(thread_id, node_id, filename)
        try:
            response = self.client.get_object(Bucket=self.bucket, Key=key)
        except Exception as e:
            if _is_not_found(e):
                raise ArtifactNotFound(key) from None
            raise
        return response["Body"].read()

    def exists(self, thread_id, node_id, filename) -> bool:
        try:
            self.client.head_object(Bucket=self.bucket, Key=self._key(thread_id, node_id, filename))
            return True
        except Exception as e:
            if _is_not_found(e):
                return False
            raise

    def list_artifacts(self, thread_id, node_id=None):
        _check_part("thread_id", thread_id)
        prefix = f"{thread_id}/" if node_id is None else f"{thread_id}/{_check_part('node_id', node_id)}/"
        items = []
        paginator = self.client.get_paginator("list_objects_v2")
        for page in paginator.paginate(Bucket=self.bucket, Prefix=prefix):
            for obj in page.get("Contents", []):
                parts = obj["Key"].split("/")
                if len(parts) != 3:
                    continue
                modified = obj.get("LastModified")
                items.append({
                    "thread_id": thread_id,
                    "node_id": parts[1],
                    "filename": parts[2],
                    "size": obj.get("Size", 0),
                    "last_modified": modified.isoformat() if modified else None,
                })
        return sorted(items, key=lambda i: (i["node_id"], i["filename"]))

    def get_url(self, thread_id, node_id, filename):
        """A presigned GET URL, valid for `url_expiry_seconds`."""
        return self.client.generate_presigned_url(
            "get_object",
            Params={"Bucket": self.bucket, "Key": self._key(thread_id, node_id, filename)},
            ExpiresIn=self.url_expiry_seconds,
        )


def _is_not_found(error: Exception) -> bool:
    response = getattr(error, "response", None) or {}
    code = str((response.get("Error") or {}).get("Code", ""))
    return code in ("404", "NoSuchKey", "NotFound")


def get_artifact_store() -> BaseArtifactStore:
    bucket = os.getenv("S3_BUCKET")
    if bucket:
        return S3ArtifactStore(bucket)
    return LocalArtifactStore()
