import io
import os
import shutil
import tempfile
import unittest
from datetime import datetime, timezone
from unittest import mock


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

