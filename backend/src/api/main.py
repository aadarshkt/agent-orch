import os
from pathlib import Path
from fastapi import FastAPI
from fastapi.middleware.cors import CORSMiddleware
from contextlib import asynccontextmanager
from src.db.session import init_db
from src.engine.checkpointer import init_checkpointer, close_checkpointer
from src.api.routes import workflows, mcp, events, node_types, agents, runtimes, triggers, artifacts
from src.registry.seed_node_types import seed_node_types
from src.registry.seed_workflows import seed_default_workflows
from src.config.parser import load_runtimes
from src.registry.runtime_registry import register_runtimes

# Ensure executors are registered on import
import src.executors  # noqa: F401

@asynccontextmanager
async def lifespan(app: FastAPI):
    # Startup: initialize database tables, seed data, and checkpointer
    try:
        init_db()
        print("Database tables initialized.")
    except Exception as e:
        print(f"Database initialization failed: {e}")
    
    # Seed built-in node types (idempotent)
    try:
        seed_node_types()
    except Exception as e:
        print(f"Node type seeding failed: {e}")

    # Load runtime presets from YAML
    try:
        config_dir = Path(__file__).resolve().parent.parent.parent / "config"
        runtimes_path = os.getenv("RUNTIMES_CONFIG", str(config_dir / "runtimes.yaml"))
        register_runtimes(load_runtimes(runtimes_path))
        print(f"Loaded runtimes from {runtimes_path}")
    except Exception as e:
        print(f"Runtime loading failed: {e}")

    # Seed default workflows from config (idempotent)
    try:
        seed_default_workflows()
    except Exception as e:
        print(f"Workflow seeding failed: {e}")

    init_checkpointer(app)
    
    yield
    
    # Shutdown: clean up connection pools
    close_checkpointer(app)

app = FastAPI(title="Agent Orchestrator API", version="2.0.0", lifespan=lifespan)

# CORS: comma-separated origins via CORS_ORIGINS. Unset falls back to local dev
# origins; "*" is only valid when credentials are not allowed.
DEFAULT_CORS_ORIGINS = [
    "http://localhost:3000",
    "http://localhost:3001",
    "http://127.0.0.1:3000",
    "http://127.0.0.1:3001",
]


def cors_config():
    raw = os.getenv("CORS_ORIGINS", "").strip()
    if not raw:
        return DEFAULT_CORS_ORIGINS, True
    origins = [origin.strip() for origin in raw.split(",") if origin.strip()]
    return origins, "*" not in origins


cors_origins, cors_allow_credentials = cors_config()

app.add_middleware(
    CORSMiddleware,
    allow_origins=cors_origins,
    allow_credentials=cors_allow_credentials,
    allow_methods=["*"],
    allow_headers=["*"],
)

app.include_router(node_types.router, prefix="/node-types", tags=["Node Types"])
app.include_router(agents.router, prefix="/agents", tags=["Agents"])
app.include_router(workflows.router, prefix="/workflows", tags=["Workflows"])
app.include_router(artifacts.router, prefix="/workflows", tags=["Artifacts"])
app.include_router(runtimes.router, prefix="/runtimes", tags=["Runtimes"])
app.include_router(mcp.router, prefix="/mcp-registry", tags=["MCP Registry"])
app.include_router(events.router, prefix="/events", tags=["Events"])
app.include_router(triggers.router, prefix="/triggers", tags=["Triggers"])
