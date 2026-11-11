"""
Seed Workflows (declarative YAML import on startup).

Ensures default workflows (such as sample_oss_test_and_review.yaml)
are seeded into the database idempotently on application startup.
"""
from pathlib import Path
from src.db.session import SessionLocal
from src.config.parser import load_workflow_spec
from src.api.routes.workflows import _import_workflow_spec


DEFAULT_WORKFLOW_FILES = [
    "sample_oss_test_and_review.yaml",
]


def seed_default_workflows():
    """
    Idempotent seeder: imports default workflow YAML files into the database.
    Call during application startup after runtimes are registered.
    """
    config_dir = Path(__file__).resolve().parent.parent.parent / "config"
    db = SessionLocal()
    try:
        for filename in DEFAULT_WORKFLOW_FILES:
            file_path = config_dir / filename
            if not file_path.exists():
                continue
            try:
                spec = load_workflow_spec(str(file_path))
                workflow = _import_workflow_spec(spec, db)
                print(f"  Seeded workflow: {workflow.name} ({workflow.id})")
            except Exception as e:
                print(f"  Failed to seed workflow from {filename}: {e}")
    finally:
        db.close()
