"""
Bring the database schema to the latest Alembic revision.

Databases created before Alembic was adopted already have the tables but no
`alembic_version` row, so `upgrade head` would try to create them again. Those
are caught up once with init_db() (which only adds what is missing) and stamped
at head; from then on they migrate like any other.

Run with:
    PYTHONPATH=. python -m src.db.migrate
"""
from pathlib import Path

from alembic import command
from alembic.config import Config
from sqlalchemy import inspect

from src.db.session import engine, init_db

BACKEND_DIR = Path(__file__).resolve().parent.parent.parent


def main() -> None:
    cfg = Config(str(BACKEND_DIR / "alembic.ini"))
    inspector = inspect(engine)
    if inspector.has_table("workflows") and not inspector.has_table("alembic_version"):
        print("Existing schema has no Alembic revision; adding missing tables and stamping head.")
        init_db()
        command.stamp(cfg, "head")
    command.upgrade(cfg, "head")


if __name__ == "__main__":
    main()
