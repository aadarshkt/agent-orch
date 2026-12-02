import json
import os
import tempfile
import textwrap
import unittest

from src.config.loader import ConfigError, load_experiment, load_tasks, parse_experiment
from src.config.schema import parse_duration

EXAMPLES = os.path.join(os.path.dirname(__file__), "..", "examples")


def minimal(**overrides):
    data = {
        "name": "exp",
        "tasks": {"source": "inline", "items": [{"id": "t1", "prompt": "do it"}]},
        "agents": [{"name": "a", "runtime": "r", "models": ["m1"]}],
    }
    data.update(overrides)
    return data


class TestDurations(unittest.TestCase):
    def test_units(self):
        self.assertEqual(parse_duration(90), 90)
        self.assertEqual(parse_duration("45s"), 45)
        self.assertEqual(parse_duration("30m"), 1800)
        self.assertEqual(parse_duration("2h"), 7200)
        self.assertEqual(parse_duration("1500ms"), 1.5)

    def test_rejects_garbage_and_non_positive(self):
        for bad in ("soon", "10d", "-5", "0", True):
            with self.assertRaises(ValueError, msg=bad):
                parse_duration(bad)


class TestExperimentSpec(unittest.TestCase):
    def test_example_validates(self):
        path = os.path.join(EXAMPLES, "hello", "experiment.yaml")
        spec = load_experiment(path)
        tasks = load_tasks(spec, os.path.dirname(path))
        self.assertEqual([t.id for t in tasks], ["greet", "greet-fail"])
        self.assertTrue(tasks[0].prompt.startswith("Write a greeting"))
        self.assertEqual(spec.limits.timeout, 120)

    def test_unknown_keys_are_errors(self):
        with self.assertRaises(ConfigError) as ctx:
            parse_experiment(minimal(budjet={"total_usd": 5}))
        self.assertIn("budjet", str(ctx.exception))

    def test_model_shorthand(self):
        spec = parse_experiment(minimal(agents=[{"name": "a", "runtime": "r", "model": "m1"}]))
        self.assertEqual(spec.agents[0].models, ["m1"])

    def test_duplicate_agent_names(self):
        agent = {"name": "a", "runtime": "r", "models": ["m"]}
        with self.assertRaises(ConfigError) as ctx:
            parse_experiment(minimal(agents=[agent, agent]))
        self.assertIn("duplicate agent names: a", str(ctx.exception))

    def test_agent_needs_a_model(self):
        with self.assertRaises(ConfigError):
            parse_experiment(minimal(agents=[{"name": "a", "runtime": "r", "models": []}]))

    def test_task_source_needs_location(self):
        with self.assertRaises(ConfigError):
            parse_experiment(minimal(tasks={"source": "dir"}))
        with self.assertRaises(ConfigError):
            parse_experiment(minimal(tasks={"source": "inline"}))

    def test_task_ids_are_path_safe(self):
        for bad in ("../x", "a/b", "", "-lead"):
            with self.assertRaises(ConfigError, msg=bad):
                parse_experiment(minimal(tasks={"source": "inline", "items": [{"id": bad, "prompt": "p"}]}))


class TestTaskLoading(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp()

    def _jsonl(self, rows):
        path = os.path.join(self.dir, "tasks.jsonl")
        with open(path, "w") as f:
            f.write("\n".join(json.dumps(r) for r in rows) + "\n")
        return path

    def test_jsonl_sorted_filtered_limited(self):
        self._jsonl([{"id": f"t{i}", "prompt": "p"} for i in (3, 1, 2, 10)])
        spec = parse_experiment(minimal(tasks={"source": "jsonl", "path": "tasks.jsonl",
                                               "include": ["t1*", "t2"], "limit": 2}))
        self.assertEqual([t.id for t in load_tasks(spec, self.dir)], ["t1", "t10"])

    def test_jsonl_reports_line_numbers(self):
        path = self._jsonl([{"id": "ok", "prompt": "p"}, {"id": "bad"}])
        spec = parse_experiment(minimal(tasks={"source": "jsonl", "path": "tasks.jsonl"}))
        with self.assertRaises(ConfigError) as ctx:
            load_tasks(spec, self.dir)
        self.assertIn(f"{path}:2", str(ctx.exception))

    def test_duplicate_task_ids(self):
        self._jsonl([{"id": "a", "prompt": "p"}, {"id": "a", "prompt": "q"}])
        spec = parse_experiment(minimal(tasks={"source": "jsonl", "path": "tasks.jsonl"}))
        with self.assertRaises(ConfigError):
            load_tasks(spec, self.dir)

    def test_dir_uses_folder_name_as_id(self):
        os.makedirs(os.path.join(self.dir, "tasks", "fix-bug"))
        with open(os.path.join(self.dir, "tasks", "fix-bug", "task.yaml"), "w") as f:
            f.write(textwrap.dedent("""\
                prompt: inline prompt wins
                timeout: 5m
            """))
        spec = parse_experiment(minimal(tasks={"source": "dir", "path": "tasks"}))
        [task] = load_tasks(spec, self.dir)
        self.assertEqual((task.id, task.prompt, task.timeout), ("fix-bug", "inline prompt wins", 300))

    def test_empty_match_is_an_error(self):
        self._jsonl([{"id": "a", "prompt": "p"}])
        spec = parse_experiment(minimal(tasks={"source": "jsonl", "path": "tasks.jsonl", "include": ["zzz"]}))
        with self.assertRaises(ConfigError):
            load_tasks(spec, self.dir)
