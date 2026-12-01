"""
Tests for the hardened Docker sandbox (src.sandbox).

No Docker needed: a stand-in `docker` script records its arguments and plays
the container, writing into the mounted workspace the way an agent would.
"""
import asyncio
import json
import os
import shutil
import stat
import tempfile
import textwrap
import unittest
from types import SimpleNamespace
from unittest import mock

from src.executors.cli_agent_executor import CliAgentExecutor
from src.registry.base_executor import ExecutionContext
from src.sandbox.base import SandboxError, collect_files, resolve_inside
from src.sandbox.docker_sandbox import (
    DEFAULT_PIDS_LIMIT,
    DockerSandboxProvider,
    check_mount_source,
)
from src.storage.artifact_store import LocalArtifactStore

# Behaves like `docker`: logs each invocation, and for `run` acts as the
# container. The FAKE_* variables pick what the "container" does.
FAKE_DOCKER = textwrap.dedent("""\
    #!/bin/bash
    echo "$*" >> "$FAKE_DOCKER_LOG"
    [ "$1" = "run" ] || exit 0
    ws=""
    prev=""
    for a in "$@"; do
      if [ "$prev" = "-v" ]; then ws="${a%%:/workspace}"; fi
      prev="$a"
    done
    echo "line one"
    echo "line two" >&2
    if [ -n "$FAKE_WRITE" ]; then
      mkdir -p "$ws/out" "$ws/.agent"
      echo "# report" > "$ws/out/report.md"
      echo '{"ok": true}' > "$ws/.agent/outputs.json"
    fi
    if [ -n "$FAKE_PLANT_LINKS" ]; then
      mkdir -p "$ws/out" "$ws/.agent"
      ln -s "$FAKE_PLANT_LINKS" "$ws/out/leak.md"
      rm -f "$ws/.agent/outputs.json"
      ln -s "$FAKE_PLANT_LINKS" "$ws/.agent/outputs.json"
    fi
    # exec, like the real client: killing it leaves nothing holding the pipe.
    [ -n "$FAKE_SLEEP" ] && exec sleep "$FAKE_SLEEP"
    exit "${FAKE_EXIT:-0}"
""")


class SandboxTestCase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="sandbox-test-")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.docker = os.path.join(self.tmp, "docker")
        with open(self.docker, "w") as f:
            f.write(FAKE_DOCKER)
        os.chmod(self.docker, os.stat(self.docker).st_mode | stat.S_IEXEC)
        self.log = os.path.join(self.tmp, "docker.log")
        self.env = mock.patch.dict(os.environ, {"FAKE_DOCKER_LOG": self.log})
        self.env.start()
        self.addCleanup(self.env.stop)
        self.provider = DockerSandboxProvider(docker_bin=self.docker)
        self.workspace = os.path.join(self.tmp, "ws", "node")

    def calls(self):
        if not os.path.exists(self.log):
            return []
        with open(self.log) as f:
            return [line.split() for line in f.read().splitlines()]


class TestRunArgs(SandboxTestCase):
    def _args(self, **kw):
        sandbox = self.provider.create(self.workspace, "img:1", **kw)
        return sandbox, sandbox.run_args(["run", "--fast"])

    def test_hardening_flags(self):
        _, args = self._args()
        self.assertIn("--cap-drop=ALL", args)
        self.assertIn("--security-opt=no-new-privileges", args)
        self.assertIn(f"--pids-limit={DEFAULT_PIDS_LIMIT}", args)
        self.assertEqual(DEFAULT_PIDS_LIMIT, 256)
        self.assertNotIn("--privileged", args)

    def test_resource_limits_from_runtime(self):
        _, args = self._args(resource_limits={"cpus": "1.5", "memory": "512m", "pids": 64})
        self.assertEqual(args[args.index("--cpus") + 1], "1.5")
        self.assertEqual(args[args.index("--memory") + 1], "512m")
        # No swap on top of the memory limit.
        self.assertEqual(args[args.index("--memory-swap") + 1], "512m")
        self.assertIn("--pids-limit=64", args)

    def test_default_limits_always_apply(self):
        _, args = self._args(resource_limits={})
        self.assertIn("--cpus", args)
        self.assertIn("--memory", args)

    def test_only_the_workspace_is_mounted(self):
        sandbox, args = self._args()
        mounts = [args[i + 1] for i, a in enumerate(args) if a in ("-v", "--volume", "--mount")]
        self.assertEqual(mounts, [f"{self.workspace}:/workspace"])
        self.assertFalse(any("docker.sock" in a for a in args))
        self.assertEqual(args[args.index("-w") + 1], "/workspace")

    def test_env_file_not_dash_e(self):
        env_file = os.path.join(self.workspace, ".agent", "env")
        _, args = self._args(env_file=env_file)
        self.assertEqual(args[args.index("--env-file") + 1], env_file)
        self.assertNotIn("-e", args)

    def test_named_and_removed_on_exit(self):
        sandbox, args = self._args(name_hint="abc12345-coder")
        self.assertIn("--rm", args)
        self.assertEqual(args[args.index("--name") + 1], sandbox.name)
        self.assertTrue(sandbox.name.startswith("agent-orch-abc12345-coder-"))
        self.assertEqual(args[-3:], ["img:1", "run", "--fast"])

    def test_overrides_entrypoint_when_command_present(self):
        sandbox = self.provider.create(self.workspace, "img:1")
        args_with_cmd = sandbox.run_args(["sh", "-lc", "echo hi"])
        self.assertIn("--entrypoint", args_with_cmd)
        self.assertEqual(args_with_cmd[args_with_cmd.index("--entrypoint") + 1], "")
        self.assertLess(args_with_cmd.index("--entrypoint"), args_with_cmd.index("img:1"))

        args_empty = sandbox.run_args([])
        self.assertNotIn("--entrypoint", args_empty)

    def test_no_platform_by_default(self):
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("SANDBOX_PLATFORM", None)
            os.environ.pop("DOCKER_DEFAULT_PLATFORM", None)
            _, args = self._args()
        self.assertNotIn("--platform", args)

    def test_platform_from_runtime(self):
        _, args = self._args(platform="linux/amd64")
        self.assertEqual(args[args.index("--platform") + 1], "linux/amd64")
        self.assertLess(args.index("--platform"), args.index("img:1"))

    def test_platform_from_env(self):
        with mock.patch.dict(os.environ, {"DOCKER_DEFAULT_PLATFORM": "linux/amd64"}):
            os.environ.pop("SANDBOX_PLATFORM", None)
            _, args = self._args()
        self.assertEqual(args[args.index("--platform") + 1], "linux/amd64")
        with mock.patch.dict(os.environ, {"SANDBOX_PLATFORM": "linux/arm64", "DOCKER_DEFAULT_PLATFORM": "linux/amd64"}):
            _, args = self._args()
        self.assertEqual(args[args.index("--platform") + 1], "linux/arm64")

    def test_container_name_is_sanitized(self):
        sandbox, _ = self._args(name_hint="t/1 node;rm -rf")
        self.assertRegex(sandbox.name, r"^[a-zA-Z0-9][a-zA-Z0-9_.-]+$")


class TestDockerSocket(SandboxTestCase):
    def test_refuses_socket_and_its_parents(self):
        for path in ("/var/run/docker.sock", "/var/run", "/var", "/run", "/"):
            with self.subTest(path=path), self.assertRaises(SandboxError):
                check_mount_source(path)

    def test_refuses_docker_host_socket(self):
        sock_dir = os.path.join(self.tmp, "sockdir")
        os.makedirs(sock_dir)
        with mock.patch.dict(os.environ, {"DOCKER_HOST": f"unix://{sock_dir}/docker.sock"}):
            with self.assertRaises(SandboxError):
                check_mount_source(sock_dir)
            with self.assertRaises(SandboxError):
                self.provider.create(sock_dir, "img:1")

    def test_ordinary_workspace_is_fine(self):
        check_mount_source(self.workspace)


class TestExecution(SandboxTestCase):
    def test_streams_output_and_returns_exit_code(self):
        sandbox = self.provider.create(self.workspace, "img:1")
        seen = []

        async def on_output(line):
            seen.append(line)

        result = asyncio.run(sandbox.run(["go"], timeout=10, on_output=on_output))
        self.assertEqual(result.exit_code, 0)
        self.assertEqual(seen, ["line one", "line two"])
        self.assertEqual(result.output, "line one\nline two")
        self.assertEqual(self.calls()[0][:2], ["run", "--rm"])

    def test_nonzero_exit(self):
        sandbox = self.provider.create(self.workspace, "img:1")
        with mock.patch.dict(os.environ, {"FAKE_EXIT": "3"}):
            result = asyncio.run(sandbox.run([], timeout=10))
        self.assertEqual(result.exit_code, 3)

    def test_timeout_removes_the_container(self):
        sandbox = self.provider.create(self.workspace, "img:1")
        with mock.patch.dict(os.environ, {"FAKE_SLEEP": "5"}):
            with self.assertRaises(TimeoutError):
                asyncio.run(sandbox.run([], timeout=0.3))
        # Killing the client isn't enough; the container itself must go.
        self.assertIn(["rm", "-f", sandbox.name], self.calls())

    def test_destroy_is_idempotent(self):
        sandbox = self.provider.create(self.workspace, "img:1")
        asyncio.run(sandbox.destroy())
        asyncio.run(sandbox.destroy())
        self.assertEqual(self.calls(), [["rm", "-f", sandbox.name]] * 2)


class TestWorkspaceIsolation(SandboxTestCase):
    def test_create_wipes_a_previous_attempt(self):
        os.makedirs(os.path.join(self.workspace, ".agent"))
        outside = os.path.join(self.tmp, "host-file")
        with open(outside, "w") as f:
            f.write("host")
        # An earlier container left a link aimed at a host file.
        os.symlink(outside, os.path.join(self.workspace, ".agent", "env"))

        sandbox = self.provider.create(self.workspace, "img:1")
        sandbox.stage_bytes(".agent/env", b"SECRET=1\n")

        with open(outside) as f:
            self.assertEqual(f.read(), "host")
        self.assertFalse(os.path.islink(os.path.join(self.workspace, ".agent", "env")))

    def test_stage_refuses_to_escape(self):
        sandbox = self.provider.create(self.workspace, "img:1")
        for dest in ("../x", "/etc/passwd", "a/../../x"):
            with self.subTest(dest=dest), self.assertRaises(SandboxError):
                sandbox.stage_bytes(dest, b"x")

    def test_stage_does_not_write_through_links(self):
        sandbox = self.provider.create(self.workspace, "img:1")
        outside_dir = os.path.join(self.tmp, "outside")
        os.makedirs(outside_dir)
        os.symlink(outside_dir, os.path.join(self.workspace, "linked"))
        with self.assertRaises(SandboxError):
            sandbox.stage_bytes("linked/file", b"x")
        self.assertEqual(os.listdir(outside_dir), [])

    def test_stage_copies_files_and_directories(self):
        sandbox = self.provider.create(self.workspace, "img:1")
        src_dir = os.path.join(self.tmp, "src")
        os.makedirs(os.path.join(src_dir, "sub"))
        with open(os.path.join(src_dir, "sub", "a.txt"), "w") as f:
            f.write("a")
        sandbox.stage(src_dir, "inputs")
        sandbox.stage(os.path.join(src_dir, "sub", "a.txt"), "single/a.txt")
        self.assertTrue(os.path.isfile(os.path.join(self.workspace, "inputs", "sub", "a.txt")))
        self.assertTrue(os.path.isfile(os.path.join(self.workspace, "single", "a.txt")))

    def test_collect_drops_links_out_of_the_workspace(self):
        sandbox = self.provider.create(self.workspace, "img:1")
        secret = os.path.join(self.tmp, "secret")
        with open(secret, "w") as f:
            f.write("host secret")
        os.makedirs(os.path.join(self.workspace, "out"))
        with open(os.path.join(self.workspace, "out", "ok.md"), "w") as f:
            f.write("fine")
        os.symlink(secret, os.path.join(self.workspace, "out", "leak.md"))
        # A link that stays inside the workspace is harmless.
        os.symlink("ok.md", os.path.join(self.workspace, "out", "alias.md"))

        found = [os.path.basename(p) for p in sandbox.collect(["out/*.md", "../secret", "/etc/*"])]
        self.assertEqual(found, ["alias.md", "ok.md"])

    def test_resolve_inside(self):
        os.makedirs(self.workspace)
        self.assertEqual(
            resolve_inside(self.workspace, "a/b"),
            os.path.join(os.path.realpath(self.workspace), "a", "b"),
        )
        with self.assertRaises(SandboxError):
            resolve_inside(self.workspace, "..")


class TestCliAgentRunsInSandbox(SandboxTestCase):
    """The executor's container goes through the hardened provider end to end."""

    def setUp(self):
        super().setUp()
        runtime = SimpleNamespace(
            name="fake", image="img:1", command=["/agent/run.sh"], env={},
            required_env=[], resource_limits={"memory": "1g"}, timeout=30,
        )
        self.store = LocalArtifactStore(os.path.join(self.tmp, "store"))
        for target, value in [
            ("src.executors.cli_agent_executor.resolve_runtime", lambda name: runtime),
            ("src.executors.cli_agent_executor.get_registry_creds",
             lambda: {"username": None, "password": None, "registry": None}),
            ("src.executors.cli_agent_executor.get_artifact_store", lambda: self.store),
        ]:
            p = mock.patch(target, value)
            p.start()
            self.addCleanup(p.stop)
        root = mock.patch.dict(os.environ, {"WORKSPACE_ROOT": os.path.join(self.tmp, "root")})
        root.start()
        self.addCleanup(root.stop)

        self.executor = CliAgentExecutor()
        self.executor.sandbox_provider = self.provider

    def _execute(self):
        return asyncio.run(self.executor.execute(
            {"id": "coder", "agent_name": "Coder",
             "params": {"runtime": "fake", "artifacts": ["out/*.md"]}},
            {"messages": [], "artifacts": {}},
            ExecutionContext(thread_id="thread-1", event_bus=None),
        ))

    def test_run_is_hardened_and_collects_artifacts(self):
        with mock.patch.dict(os.environ, {"FAKE_WRITE": "1"}):
            result = self._execute()

        run = next(c for c in self.calls() if c[0] == "run")
        self.assertIn("--cap-drop=ALL", run)
        self.assertIn("--security-opt=no-new-privileges", run)
        self.assertIn("--pids-limit=256", run)
        self.assertEqual(run[run.index("--memory") + 1], "1g")
        self.assertEqual(run[-2:], ["img:1", "/agent/run.sh"])

        self.assertEqual(result["status"], "completed")
        self.assertEqual(result["artifacts"]["coder_exit_code"], 0)
        self.assertEqual(result["artifacts"]["coder_outputs"], {"ok": True})
        [report] = result["artifacts"]["coder_artifacts"]
        self.assertTrue(report.endswith(os.path.join("out", "report.md")))
        self.assertEqual(self.store.download("thread-1", "coder", "report.md"), b"# report\n")

    def test_planted_links_are_not_followed(self):
        secret = os.path.join(self.tmp, "secret.json")
        with open(secret, "w") as f:
            json.dump({"stolen": True}, f)

        with mock.patch.dict(os.environ, {"FAKE_PLANT_LINKS": secret}):
            result = self._execute()

        self.assertEqual(result["artifacts"]["coder_artifacts"], [])
        self.assertEqual(result["artifacts"]["coder_outputs"], {})
        # Only the node's own artifacts matter here; its run record (prompt,
        # log) lives under coder--run and is written by the backend, not the agent.
        self.assertEqual(self.store.list_artifacts("thread-1", "coder"), [])

    def test_failed_container_fails_the_node(self):
        with mock.patch.dict(os.environ, {"FAKE_EXIT": "2"}):
            result = self._execute()
        self.assertEqual(result["status"], "failed")
        self.assertIn("code 2", result["error"])


if __name__ == "__main__":
    unittest.main()
