import os

from fastapi import FastAPI, Request
from fastapi.middleware.cors import CORSMiddleware
from fastapi.responses import JSONResponse

from src.api.routes import experiments, fleet, trials

app = FastAPI(title="agent-orch API", version="0.3.0")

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


@app.exception_handler(NotImplementedError)
async def not_built(_request: Request, exc: NotImplementedError):
    # Scaffolded routes answer 501 with the milestone that builds them.
    return JSONResponse(status_code=501, content={"detail": str(exc) or "not implemented"})


@app.get("/health", tags=["Health"])
def health():
    return {"ok": True}


app.include_router(experiments.router, prefix="/experiments", tags=["Experiments"])
app.include_router(trials.router, prefix="/trials", tags=["Trials"])
app.include_router(fleet.router, prefix="/fleet", tags=["Fleet"])
