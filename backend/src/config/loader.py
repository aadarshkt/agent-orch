"""Read experiment files and their task sets from disk."""
import fnmatch
import json
import os
from typing import List

import yaml
from pydantic import ValidationError

from src.config.schema import ExperimentSpec, TaskSpec


class ConfigError(ValueError):
    pass


def _format(e: ValidationError, where: str) -> ConfigError:
    lines = [f"{where}: invalid configuration"]
    for err in e.errors():
        loc = ".".join(str(part) for part in err.get("loc", ())) or "(root)"
        lines.append(f"  - {loc}: {err.get('msg', 'invalid')}")
    return ConfigError("\n".join(lines))


def _read_yaml(path: str):
    try:
        with open(path, encoding="utf-8") as f:
            data = yaml.safe_load(f)
    except OSError as e:
        raise ConfigError(f"{path}: {e.strerror}") from e
    except yaml.YAMLError as e:
        raise ConfigError(f"{path}: not valid YAML: {e}") from e
    if data is None:
        raise ConfigError(f"{path}: file is empty")
    return data


def parse_experiment(data: dict, where: str = "experiment") -> ExperimentSpec:
    try:
        return ExperimentSpec.model_validate(data)
    except ValidationError as e:
        raise _format(e, where) from e


def load_experiment(path: str) -> ExperimentSpec:
    return parse_experiment(_read_yaml(path), path)


def load_tasks(spec: ExperimentSpec, base_dir: str) -> List[TaskSpec]:
    """The experiment's tasks, filtered by `include` and cut to `limit`.

    Relative task paths resolve against `base_dir`, the experiment file's
    directory, so an experiment folder can be moved as a unit. Order is
    sorted by task id so the same file always yields the same task list.
    """
    source = spec.tasks
    if source.source == "inline":
        tasks = list(source.items)
    else:
        path = source.path if os.path.isabs(source.path) else os.path.join(base_dir, source.path)
        tasks = _load_dir(path) if source.source == "dir" else _load_jsonl(path)

    tasks.sort(key=lambda t: t.id)
    ids = [t.id for t in tasks]
    dupes = sorted({i for i in ids if ids.count(i) > 1})
    if dupes:
        raise ConfigError(f"duplicate task ids: {', '.join(dupes)}")
    if source.include:
        tasks = [t for t in tasks if any(fnmatch.fnmatchcase(t.id, g) for g in source.include)]
    if source.limit:
        tasks = tasks[: source.limit]
    if not tasks:
        raise ConfigError("the task source matched no tasks")
    return tasks


def _load_dir(path: str) -> List[TaskSpec]:
    if not os.path.isdir(path):
        raise ConfigError(f"{path}: task directory not found")
    tasks = []
    for name in sorted(os.listdir(path)):
        task_file = os.path.join(path, name, "task.yaml")
        if not os.path.isfile(task_file):
            continue
        data = _read_yaml(task_file)
        if not isinstance(data, dict):
            raise ConfigError(f"{task_file}: expected a mapping")
        data.setdefault("id", name)
        prompt_file = os.path.join(path, name, "prompt.md")
        if "prompt" not in data and os.path.isfile(prompt_file):
            with open(prompt_file, encoding="utf-8") as f:
                data["prompt"] = f.read()
        try:
            tasks.append(TaskSpec.model_validate(data))
        except ValidationError as e:
            raise _format(e, task_file) from e
    return tasks


def _load_jsonl(path: str) -> List[TaskSpec]:
    tasks = []
    try:
        with open(path, encoding="utf-8") as f:
            for lineno, line in enumerate(f, 1):
                if not line.strip():
                    continue
                where = f"{path}:{lineno}"
                try:
                    tasks.append(TaskSpec.model_validate(json.loads(line)))
                except json.JSONDecodeError as e:
                    raise ConfigError(f"{where}: not valid JSON: {e}") from e
                except ValidationError as e:
                    raise _format(e, where) from e
    except OSError as e:
        raise ConfigError(f"{path}: {e.strerror}") from e
    return tasks
