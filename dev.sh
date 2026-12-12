#!/usr/bin/env bash
# =============================================================================
# dev.sh — Local development startup script for agent-orch
#
# What this does:
#   1. Ensures PostgreSQL is running (via Docker on port 5433)
#   2. Waits for Postgres to be healthy
#   3. Builds the Go backend binaries into backend/bin
#   4. Applies database migrations (orch admin migrate)
#   5. Starts the API
#   6. Starts the LLM gateway and the trial runner
#   7. Installs Node dependencies and starts the Next.js frontend
#
# Usage:
#   chmod +x dev.sh
#   ./dev.sh
#
# Requirements:
#   - Docker (for Postgres)            OR  a local Postgres on port 5433
#   - Go 1.26+ (or Docker: dev.sh then builds the backend in a container)
#   - Node.js 18+
# =============================================================================

set -euo pipefail

# ─── Colours ──────────────────────────────────────────────────────────────────
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
CYAN='\033[0;36m'
BOLD='\033[1m'
NC='\033[0m'

log()    { echo -e "${CYAN}${BOLD}[dev]${NC} $*"; }
ok()     { echo -e "${GREEN}${BOLD}[ok]${NC} $*"; }
warn()   { echo -e "${YELLOW}${BOLD}[warn]${NC} $*"; }
err()    { echo -e "${RED}${BOLD}[err]${NC} $*" >&2; }

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BACKEND_DIR="$SCRIPT_DIR/backend"
FRONTEND_DIR="$SCRIPT_DIR/frontend"

# ─── Config (mirrors backend/.env) ────────────────────────────────────────────
PG_CONTAINER="agent-orch-postgres"
PG_PORT=5433
PG_USER="postgres"
PG_PASSWORD="postgres"
PG_DB="postgres"
BACKEND_PORT="${BACKEND_PORT:-8010}"
FRONTEND_PORT="${FRONTEND_PORT:-3001}"
GATEWAY_PORT="${GATEWAY_PORT:-8020}"

stop_existing_services() {
  log "Stopping processes using ports ${BACKEND_PORT}, ${GATEWAY_PORT} and ${FRONTEND_PORT}…"

  for port in "$BACKEND_PORT" "$GATEWAY_PORT" "$FRONTEND_PORT"; do
    local pids
    pids=$(lsof -ti :"$port" 2>/dev/null || true)
    if [[ -n "$pids" ]]; then
      kill -9 $pids 2>/dev/null || true
      ok "Stopped process(es) using port $port."
    fi
  done
}


# ─── Cleanup on exit ──────────────────────────────────────────────────────────
BACKEND_PID=""
GATEWAY_PID=""
RUNNER_PID=""
FRONTEND_PID=""

stop_pid() {
  local pid="$1" name="$2"
  if [[ -n "$pid" ]] && kill "$pid" 2>/dev/null; then
    ok "$name stopped"
  fi
}

cleanup() {
  echo ""
  log "Shutting down services…"
  stop_pid "$BACKEND_PID" "Backend"
  stop_pid "$GATEWAY_PID" "Gateway"
  # SIGTERM lets the runner drain its trials; wait so it isn't orphaned.
  if [[ -n "$RUNNER_PID" ]] && kill "$RUNNER_PID" 2>/dev/null; then
    wait "$RUNNER_PID" 2>/dev/null || true
    ok "Runner stopped"
  fi
  stop_pid "$FRONTEND_PID" "Frontend"
}

# EXIT covers Ctrl+C, kill, and any `set -e` failure after a service started.
trap cleanup EXIT
trap 'exit 130' SIGINT
trap 'exit 143' SIGTERM

# =============================================================================
# 1. PostgreSQL via Docker
# =============================================================================
start_postgres() {
  log "Checking PostgreSQL…"

  if ! command -v docker &>/dev/null; then
    warn "Docker not found — assuming a local Postgres is already running on port $PG_PORT."
    return
  fi

  # If container already running, leave it alone
  if docker ps --format '{{.Names}}' | grep -q "^${PG_CONTAINER}$"; then
    ok "Postgres container '${PG_CONTAINER}' is already running."
    return
  fi

  # If container exists but is stopped, start it
  if docker ps -a --format '{{.Names}}' | grep -q "^${PG_CONTAINER}$"; then
    log "Starting existing Postgres container '${PG_CONTAINER}'…"
    docker start "$PG_CONTAINER" >/dev/null
  else
    log "Creating and starting Postgres container '${PG_CONTAINER}'…"
    docker run -d \
      --name "$PG_CONTAINER" \
      -e POSTGRES_USER="$PG_USER" \
      -e POSTGRES_PASSWORD="$PG_PASSWORD" \
      -e POSTGRES_DB="$PG_DB" \
      -p "${PG_PORT}:5432" \
      postgres:16-alpine \
      >/dev/null
  fi

  ok "Postgres container started."
}

wait_for_postgres() {
  log "Waiting for Postgres to accept connections on port ${PG_PORT}…"
  local retries=30
  local i=0

  # Try pg_isready locally first, then fall back to running it inside the container
  until pg_isready -h localhost -p "$PG_PORT" -U "$PG_USER" -d "$PG_DB" &>/dev/null 2>&1 \
     || docker exec "$PG_CONTAINER" pg_isready -U "$PG_USER" &>/dev/null 2>&1; do
    i=$((i + 1))
    if [[ $i -ge $retries ]]; then
      err "Postgres did not become ready in time. Exiting."
      exit 1
    fi
    echo -n "."
    sleep 1
  done

  echo ""
  ok "Postgres is ready."
}

# =============================================================================
# 2. Go backend binaries
# =============================================================================
build_backend() {
  log "Building the Go backend…"

  cd "$BACKEND_DIR"
  # api, gateway, runner and the orch CLI, all into backend/bin.
  if command -v go &>/dev/null; then
    go build -o bin/ ./cmd/...
  elif command -v docker &>/dev/null; then
    # No local Go: build static Linux binaries in the official image (the
    # module and build caches live in a named volume, so reruns are quick),
    # then hand them back to this user.
    warn "Go not found; building in the golang:1.26-alpine container (install Go 1.26+ to skip this)."
    docker run --rm \
      -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
      -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod \
      -v agent-orch-gocache:/cache -v "$BACKEND_DIR:/src" -w /src \
      golang:1.26-alpine \
      sh -c "go build -o bin/ ./cmd/... && chown -R $(id -u):$(id -g) bin"
  else
    err "Neither Go nor Docker is installed! Install Go 1.26+ (https://go.dev/dl/)."
    exit 1
  fi
  ok "Backend built into backend/bin."
}

# =============================================================================
# 3. Database migrations
# =============================================================================
run_migrations() {
  log "Applying database migrations…"
  cd "$BACKEND_DIR"

  # Ensure .env exists (the binaries read it from backend/).
  if [[ ! -f ".env" ]]; then
    cp .env.example .env
    warn "Created .env from .env.example — edit it if needed."
  fi

  # The services refuse to start without these; generate local ones once.
  for var in API_KEY_PEPPER SECRETS_MASTER_KEY; do
    if ! grep -qE "^${var}=.+" .env; then
      echo "${var}=$(openssl rand -base64 32)" >> .env
      ok "Generated ${var} in backend/.env."
    fi
  done

  ./bin/orch admin migrate
  ok "Database schema is at the latest migration."
}

# =============================================================================
# 4. API
# =============================================================================
start_backend() {
  log "Starting the API on http://localhost:${BACKEND_PORT} …"
  cd "$BACKEND_DIR"
  # No hot reload: after changing Go code, stop dev.sh and run it again
  # (the build step above is incremental, so a rerun is quick).
  ./bin/api -addr ":${BACKEND_PORT}" &
  BACKEND_PID=$!
  ok "API started (PID $BACKEND_PID)."
}

# =============================================================================
# 5. LLM gateway and trial runner
# =============================================================================
start_gateway() {
  log "Starting LLM gateway on http://localhost:${GATEWAY_PORT} …"
  cd "$BACKEND_DIR"
  ./bin/gateway -addr ":${GATEWAY_PORT}" &
  GATEWAY_PID=$!
  ok "Gateway started (PID $GATEWAY_PID)."
}

start_runner() {
  log "Starting trial runner…"
  cd "$BACKEND_DIR"
  # gateway-only sandboxes join an internal Docker network whose only exit
  # is a relay to this gateway (scripts/gateway-network.sh, BUILD_GUIDE step 8).
  if GATEWAY_PORT="$GATEWAY_PORT" ./scripts/gateway-network.sh >/dev/null; then
    ok "gateway-only network ready."
  else
    warn "Could not set up the gateway-only network; gateway-only trials will fail as infra."
  fi
  GATEWAY_NETWORK="agent-orch-gateway" \
  GATEWAY_URL="http://agent-orch-gateway-relay:${GATEWAY_PORT}" \
    ./bin/runner &
  RUNNER_PID=$!
  ok "Runner started (PID $RUNNER_PID)."
}

# =============================================================================
# 6. Next.js frontend
# =============================================================================
setup_node() {
  log "Checking Node.js environment…"

  if ! command -v node &>/dev/null; then
    err "Node.js is not installed! Please install Node.js (version 18+ recommended)."
    exit 1
  fi

  local node_version
  node_version=$(node -v)
  local major_version
  major_version=$(echo "$node_version" | sed -E 's/^v([0-9]+).*/\1/')

  if [[ "$major_version" -lt 18 ]]; then
    warn "Detected Node.js $node_version. Next.js 15+ works best with Node.js 18.18+ or 20+."
  else
    ok "Node.js version $node_version detected."
  fi

  cd "$FRONTEND_DIR"

  if [[ ! -d "node_modules" ]]; then
    log "node_modules not found. Running npm install…"
    npm install
    ok "Node dependencies installed."
  else
    # Check if native bindings (e.g., lightningcss or turbopack) match current platform
    if ! node -e "try { require('lightningcss'); } catch(e) { process.exit(1); }" &>/dev/null; then
      warn "Native bindings mismatch detected (common when moving project across OS/architectures)."
      log "Running npm install to download platform-specific binaries…"
      npm install
    else
      ok "node_modules present and verified."
    fi
  fi
}

start_frontend() {
  log "Starting Next.js frontend on http://localhost:${FRONTEND_PORT} …"
  cd "$FRONTEND_DIR"

  PORT="$FRONTEND_PORT" NEXT_PUBLIC_API_BASE="http://localhost:${BACKEND_PORT}" npm run dev -- --webpack -p "$FRONTEND_PORT" &
  FRONTEND_PID=$!

  ok "Frontend started (PID $FRONTEND_PID)."
}

# =============================================================================
# Main
# =============================================================================
main() {
  echo ""
  echo -e "${BOLD}╔══════════════════════════════════════╗${NC}"
  echo -e "${BOLD}║       agent-orch  dev  startup       ║${NC}"
  echo -e "${BOLD}╚══════════════════════════════════════╝${NC}"
  echo ""

  stop_existing_services
  start_postgres
  wait_for_postgres
  build_backend
  run_migrations
  start_backend
  start_gateway
  start_runner
  setup_node
  start_frontend

  echo ""
  echo -e "${GREEN}${BOLD}All services are up!${NC}"
  echo -e "  ${CYAN}API${NC}       http://localhost:${BACKEND_PORT}"
  echo -e "  ${CYAN}Gateway${NC}   http://localhost:${GATEWAY_PORT}"
  echo -e "  ${CYAN}Frontend${NC}  http://localhost:${FRONTEND_PORT}"
  echo ""
  echo -e "Press ${BOLD}Ctrl+C${NC} to stop everything."
  echo ""

  # Keep script alive until Ctrl-C
  wait
}

main
