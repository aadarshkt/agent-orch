# Backend image for agent-orch: the API, the gateway and the runner share it.
#
# Build from the repository root:
#   docker build -f deploy/backend.Dockerfile -t agent-orch-backend:latest .
#
# The image ships the Docker *CLI* only (no daemon). The runner needs the
# host's docker socket to start trial sandboxes; the API and gateway don't, and
# should not get it (BUILD_GUIDE, "Deploy split").

FROM golang:1.26-bookworm AS builder

WORKDIR /src
# Dependencies first, so a code change doesn't re-download them.
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...


FROM debian:bookworm-slim

# git: used by internal/gitfetch to check out task repos
RUN apt-get update \
    && apt-get install -y --no-install-recommends git ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY --from=docker:27-cli /usr/local/bin/docker /usr/local/bin/docker

# api, gateway, runner, orch
COPY --from=builder /out/ /usr/local/bin/

WORKDIR /app/backend

EXPOSE 8010

# Default command runs the API; the gateway and runner override it
# (`gateway -addr :8020`, `runner`). Apply migrations with `orch admin migrate`.
CMD ["api", "-addr", ":8010"]
