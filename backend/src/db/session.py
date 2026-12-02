import os
from pathlib import Path

from dotenv import load_dotenv
from sqlalchemy import create_engine
from sqlalchemy.orm import sessionmaker

from src.db.models import Base

load_dotenv(dotenv_path=Path(__file__).resolve().parent.parent.parent / ".env")

DEFAULT_DB_URL = "postgresql://postgres:postgres@localhost:5433/postgres?sslmode=disable"
DATABASE_URL = os.getenv("DATABASE_URL", DEFAULT_DB_URL)


def sqlalchemy_url(url: str) -> str:
    # SQLAlchemy needs the psycopg (v3) driver named explicitly.
    if url.startswith("postgresql://"):
        return url.replace("postgresql://", "postgresql+psycopg://", 1)
    return url


engine = create_engine(sqlalchemy_url(DATABASE_URL), pool_pre_ping=True)
SessionLocal = sessionmaker(autocommit=False, autoflush=False, bind=engine)


def create_all(bind=None) -> None:
    """Create every table directly. Tests only; real databases use Alembic."""
    Base.metadata.create_all(bind=bind or engine)


def get_db():
    db = SessionLocal()
    try:
        yield db
    finally:
        db.close()
