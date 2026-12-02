# Backend image for agent-orch: the API, the gateway and the runner share it.
#
# Build from the repository root:
#   docker build -f deploy/backend.Dockerfile -t agent-orch-backend:latest .
#
# The image ships the Docker *CLI* only (no daemon). The runner needs the
# host's docker socket to start trial sandboxes; the API and gateway don't, and
# should not get it (BUILD_GUIDE, "Deploy split").

FROM python:3.12-slim AS builder

ENV VIRTUAL_ENV=/opt/venv
RUN python -m venv "$VIRTUAL_ENV"
ENV PATH="$VIRTUAL_ENV/bin:$PATH"

COPY backend/requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir --upgrade pip \
    && pip install --no-cache-dir -r /tmp/requirements.txt


FROM python:3.12-slim

# git: used by git_fetcher to check out task repos
# libpq5: runtime dependency of psycopg
RUN apt-get update \
    && apt-get install -y --no-install-recommends git ca-certificates libpq5 \
    && rm -rf /var/lib/apt/lists/*

COPY --from=docker:27-cli /usr/local/bin/docker /usr/local/bin/docker

COPY --from=builder /opt/venv /opt/venv
ENV PATH="/opt/venv/bin:$PATH"

WORKDIR /app/backend
COPY backend/ /app/backend/

ENV PYTHONPATH=/app/backend

EXPOSE 8010

# Default command runs the API; the gateway and runner override it
# (uvicorn src.gateway.app:app --port 8020, python -m src.runner).
CMD ["uvicorn", "src.api.main:app", "--host", "0.0.0.0", "--port", "8010", "--workers", "1"]
