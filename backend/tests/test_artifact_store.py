import asyncio
import io
import os
import shutil
import tempfile
import unittest
import uuid
from datetime import datetime, timezone
from unittest import mock

from fastapi import FastAPI
from fastapi.testclient import TestClient
from sqlalchemy import create_engine
from sqlalchemy.orm import sessionmaker
from sqlalchemy.pool import StaticPool

from src.db.models import Base, WorkflowExecutionModel
from src.executors.cli_agent_executor import CliAgentExecutor
from src.registry.base_executor import ExecutionContext
from src.storage.artifact_store import (
    ArtifactNotFound,
    LocalArtifactStore,
    S3ArtifactStore,
    get_artifact_store,
)


class ClientError(Exception):
    """Shaped like botocore's ClientError, which carries the code in .response."""

    def __init__(self, code):
        super().__init__(code)
        self.response = {"Error": {"Code": code}}


class TestLocalArtifactStore(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp(prefix="artifacts-")
        self.addCleanup(shutil.rmtree, self.root, True)
        self.store = LocalArtifactStore(self.root)

    def test_upload_then_download(self):
        url = self.store.upload("t1", "coder", "report.md", b"# hi")
        self.assertEqual(url, "/workflows/t1/artifacts/coder/report.md")
        self.assertTrue(os.path.isfile(os.path.join(self.root, "t1", "coder", "report.md")))
        self.assertEqual(self.store.download("t1", "coder", "report.md"), b"# hi")

    def test_upload_replaces(self):
        self.store.upload("t1", "coder", "report.md", b"old")
        self.store.upload("t1", "coder", "report.md", b"new")
        self.assertEqual(self.store.download("t1", "coder", "report.md"), b"new")
        self.assertEqual(len(self.store.list_artifacts("t1")), 1)

    def test_download_missing(self):
        with self.assertRaises(ArtifactNotFound):
            self.store.download("t1", "coder", "nope.md")

    def test_list_whole_run_and_one_node(self):
        self.store.upload("t1", "reviewer", "verdict.json", b"{}")
        self.store.upload("t1", "coder", "b.md", b"bb")
        self.store.upload("t1", "coder", "a.md", b"a")
        self.store.upload("t2", "coder", "other.md", b"x")

        items = self.store.list_artifacts("t1")
        self.assertEqual(
            [(i["node_id"], i["filename"], i["size"]) for i in items],
            [("coder", "a.md", 1), ("coder", "b.md", 2), ("reviewer", "verdict.json", 2)],
        )
        self.assertTrue(all(i["thread_id"] == "t1" and i["last_modified"] for i in items))
        self.assertEqual(
            [i["filename"] for i in self.store.list_artifacts("t1", "reviewer")], ["verdict.json"]
        )

    def test_list_unknown_run_is_empty(self):
        self.assertEqual(self.store.list_artifacts("missing"), [])
        self.assertEqual(self.store.list_artifacts("missing", "coder"), [])

    def test_rejects_paths_that_escape(self):
        for args in [("..", "n", "f"), ("t", "../n", "f"), ("t", "n", "../../etc/passwd"),
                     ("t", "n", "a/b"), ("t", "n", ""), ("t", "n", "a\\b")]:
            with self.subTest(args=args), self.assertRaises(ValueError):
                self.store.upload(*args, b"x")
        with self.assertRaises(ValueError):
            self.store.list_artifacts("..")

    def test_default_root_is_under_workspace_root(self):
        with mock.patch.dict(os.environ, {"WORKSPACE_ROOT": self.root}):
            self.assertEqual(LocalArtifactStore().root, os.path.join(self.root, "artifacts"))


class TestS3ArtifactStore(unittest.TestCase):
    def setUp(self):
        self.client = mock.Mock()
        self.store = S3ArtifactStore("bucket", client=self.client)

    def test_upload_puts_object_under_run_and_node(self):
        url = self.store.upload("t1", "coder", "report.md", b"# hi")
        self.client.put_object.assert_called_once_with(
            Bucket="bucket", Key="t1/coder/report.md", Body=b"# hi"
        )
        self.assertEqual(url, "s3://bucket/t1/coder/report.md")

    def test_download_reads_body(self):
        self.client.get_object.return_value = {"Body": io.BytesIO(b"# hi")}
        self.assertEqual(self.store.download("t1", "coder", "report.md"), b"# hi")
        self.client.get_object.assert_called_once_with(Bucket="bucket", Key="t1/coder/report.md")

    def test_download_missing(self):
        self.client.get_object.side_effect = ClientError("NoSuchKey")
        with self.assertRaises(ArtifactNotFound):
            self.store.download("t1", "coder", "report.md")

    def test_download_other_errors_propagate(self):
        self.client.get_object.side_effect = ClientError("AccessDenied")
        with self.assertRaises(ClientError):
            self.store.download("t1", "coder", "report.md")

    def test_list_pages_and_parses_keys(self):
        when = datetime(2026, 11, 11, tzinfo=timezone.utc)
        paginator = self.client.get_paginator.return_value
        paginator.paginate.return_value = [
            {"Contents": [{"Key": "t1/reviewer/verdict.json", "Size": 2, "LastModified": when}]},
            {"Contents": [{"Key": "t1/coder/report.md", "Size": 4, "LastModified": when},
                          {"Key": "t1/stray-object", "Size": 1}]},
            {},
        ]

        items = self.store.list_artifacts("t1")

        self.client.get_paginator.assert_called_once_with("list_objects_v2")
        paginator.paginate.assert_called_once_with(Bucket="bucket", Prefix="t1/")
        self.assertEqual(
            [(i["node_id"], i["filename"], i["size"]) for i in items],
            [("coder", "report.md", 4), ("reviewer", "verdict.json", 2)],
        )
        self.assertEqual(items[0]["last_modified"], when.isoformat())

    def test_list_one_node_uses_its_prefix(self):
        self.client.get_paginator.return_value.paginate.return_value = []
        self.store.list_artifacts("t1", "coder")
        self.client.get_paginator.return_value.paginate.assert_called_once_with(
            Bucket="bucket", Prefix="t1/coder/"
        )

    def test_get_url_is_presigned(self):
        self.client.generate_presigned_url.return_value = "https://signed"
        self.assertEqual(self.store.get_url("t1", "coder", "report.md"), "https://signed")
        self.client.generate_presigned_url.assert_called_once_with(
            "get_object",
            Params={"Bucket": "bucket", "Key": "t1/coder/report.md"},
            ExpiresIn=3600,
        )

    def test_exists(self):
        self.assertTrue(self.store.exists("t1", "coder", "report.md"))
        self.client.head_object.side_effect = ClientError("404")
        self.assertFalse(self.store.exists("t1", "coder", "report.md"))

    def test_rejects_paths_that_escape(self):
        with self.assertRaises(ValueError):
            self.store.upload("t1", "coder", "../x", b"")
        self.client.put_object.assert_not_called()


class TestFactory(unittest.TestCase):
    def test_local_without_bucket(self):
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("S3_BUCKET", None)
            self.assertIsInstance(get_artifact_store(), LocalArtifactStore)

    def test_s3_with_bucket(self):
        fake_boto3 = mock.Mock()
        with mock.patch.dict(os.environ, {"S3_BUCKET": "runs", "S3_ENDPOINT_URL": "http://minio:9000"}), \
                mock.patch.dict("sys.modules", {"boto3": fake_boto3}):
            store = get_artifact_store()
        self.assertIsInstance(store, S3ArtifactStore)
        self.assertEqual(store.bucket, "runs")
        fake_boto3.client.assert_called_once_with("s3", endpoint_url="http://minio:9000")


class TestArtifactRoutes(unittest.TestCase):
    def setUp(self):
        engine = create_engine(
            "sqlite://", connect_args={"check_same_thread": False}, poolclass=StaticPool
        )
        Base.metadata.create_all(bind=engine)
        self.db = sessionmaker(bind=engine)()
        self.addCleanup(self.db.close)

        self.thread_id = str(uuid.uuid4())
        self.db.add(WorkflowExecutionModel(
            id=str(uuid.uuid4()), thread_id=self.thread_id, workflow_id="wf",
            status="completed", created_at=datetime.utcnow(), updated_at=datetime.utcnow(),
        ))
        self.db.commit()

        root = tempfile.mkdtemp(prefix="artifacts-")
        self.addCleanup(shutil.rmtree, root, True)
        self.store = LocalArtifactStore(root)
        self._use_store(self.store)

        from src.api.routes import artifacts
        from src.db.session import get_db

        app = FastAPI()
        app.include_router(artifacts.router, prefix="/workflows")
        app.dependency_overrides[get_db] = lambda: self.db
        self.client = TestClient(app)

    def _use_store(self, store):
        p = mock.patch("src.api.routes.artifacts.get_artifact_store", return_value=store)
        p.start()
        self.addCleanup(p.stop)

    def test_list(self):
        self.store.upload(self.thread_id, "coder", "report.md", b"# hi")
        res = self.client.get(f"/workflows/{self.thread_id}/artifacts")
        self.assertEqual(res.status_code, 200)
        [item] = res.json()
        self.assertEqual(item["node_id"], "coder")
        self.assertEqual(item["filename"], "report.md")
        self.assertEqual(item["size"], 4)
        self.assertEqual(item["url"], f"/workflows/{self.thread_id}/artifacts/coder/report.md")

    def test_list_empty_run(self):
        self.assertEqual(self.client.get(f"/workflows/{self.thread_id}/artifacts").json(), [])

    def test_unknown_run_is_404(self):
        self.assertEqual(self.client.get("/workflows/nope/artifacts").status_code, 404)
        self.assertEqual(self.client.get("/workflows/nope/artifacts/n/f.md").status_code, 404)

    def test_download_local(self):
        self.store.upload(self.thread_id, "coder", "report.md", b"# hi")
        res = self.client.get(f"/workflows/{self.thread_id}/artifacts/coder/report.md")
        self.assertEqual(res.status_code, 200)
        self.assertEqual(res.content, b"# hi")
        self.assertIn("report.md", res.headers["content-disposition"])

    def test_download_missing_is_404(self):
        res = self.client.get(f"/workflows/{self.thread_id}/artifacts/coder/missing.md")
        self.assertEqual(res.status_code, 404)

    def test_download_bad_name_is_rejected(self):
        # Encoded, so the client can't collapse it before the route sees it.
        res = self.client.get(f"/workflows/{self.thread_id}/artifacts/coder/%2E%2E")
        self.assertEqual(res.status_code, 400)
        res = self.client.get(f"/workflows/{self.thread_id}/artifacts/coder/a%5Cb")
        self.assertEqual(res.status_code, 400)

    def test_download_s3_redirects_to_presigned_url(self):
        client = mock.Mock()
        client.generate_presigned_url.return_value = "https://bucket.s3/signed"
        self._use_store(S3ArtifactStore("bucket", client=client))

        res = self.client.get(
            f"/workflows/{self.thread_id}/artifacts/coder/report.md", follow_redirects=False
        )
        self.assertEqual(res.status_code, 307)
        self.assertEqual(res.headers["location"], "https://bucket.s3/signed")

    def test_download_s3_missing_is_404(self):
        client = mock.Mock()
        client.head_object.side_effect = ClientError("404")
        self._use_store(S3ArtifactStore("bucket", client=client))
        res = self.client.get(
            f"/workflows/{self.thread_id}/artifacts/coder/report.md", follow_redirects=False
        )
        self.assertEqual(res.status_code, 404)


class TestCliAgentUsesStore(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="agent-orch-test-")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.store = LocalArtifactStore(os.path.join(self.tmp, "store"))
        p = mock.patch(
            "src.executors.cli_agent_executor.get_artifact_store", return_value=self.store
        )
        p.start()
        self.addCleanup(p.stop)
        self.executor = CliAgentExecutor()
        self.context = ExecutionContext(thread_id="t1", event_bus=None)

    def _file(self, *parts, content=b"x"):
        path = os.path.join(self.tmp, *parts)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "wb") as f:
            f.write(content)
        return path

    def test_collected_artifacts_are_uploaded(self):
        report = self._file("ws", "out", "report.md", content=b"# report")
        asyncio.run(self.executor._store_artifacts(self.context, "Coder", "coder", [report]))
        self.assertEqual(self.store.download("t1", "coder", "report.md"), b"# report")

    def test_upload_failure_is_not_fatal(self):
        report = self._file("ws", "report.md")
        with mock.patch.object(self.store, "upload", side_effect=RuntimeError("bucket gone")):
            asyncio.run(self.executor._store_artifacts(self.context, "Coder", "coder", [report]))

    def test_upstream_mounts_from_store(self):
        # The recorded path is on another machine; only the store has the file.
        self.store.upload("t1", "coder", "report.md", b"from store")
        state = {"artifacts": {"coder_artifacts": ["/other-host/ws/report.md"]}}
        node_dir = os.path.join(self.tmp, "node")

        asyncio.run(self.executor._mount_upstream_artifacts(node_dir, state, "t1"))

        dest = os.path.join(node_dir, ".agent", "context", "upstream", "coder", "report.md")
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), b"from store")

    def test_upstream_falls_back_to_workspace_path(self):
        report = self._file("ws", "report.md", content=b"local copy")
        state = {"artifacts": {"coder_artifacts": [report]}}
        node_dir = os.path.join(self.tmp, "node")

        asyncio.run(self.executor._mount_upstream_artifacts(node_dir, state, "t1"))

        dest = os.path.join(node_dir, ".agent", "context", "upstream", "coder", "report.md")
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), b"local copy")


if __name__ == "__main__":
    unittest.main()
