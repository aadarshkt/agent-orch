"""
Bring the database schema to the latest Alembic revision.

Run with:
    PYTHONPATH=. python -m src.db.migrate
"""
from pathlib import Path

from alembic import command
from alembic.config import Config

BACKEND_DIR = Path(__file__).resolve().parent.parent.parent


def main() -> None:
    command.upgrade(Config(str(BACKEND_DIR / "alembic.ini")), "head")


if __name__ == "__main__":
    main()
