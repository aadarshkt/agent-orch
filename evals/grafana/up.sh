#!/usr/bin/env bash
# Starts Grafana with the eval dashboards, reading the dev database.
#
#   ./evals/grafana/up.sh          start (or restart) at http://localhost:3002
#   RENDERER=1 ./evals/grafana/up.sh   also start the image renderer (PNG export)
#   ./evals/grafana/up.sh down     stop and remove the container (dashboards and
#                                  data stay: they live in files and in Postgres)
#
# Grafana logs in to Postgres as evals_grafana, a role that can read only the
# evals_* views and tables (not secrets, keys or the tables underneath). Its
# password, and Grafana's admin password, are generated once into
# evals/grafana/.env (gitignored). Viewing needs no login; editing needs admin.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
NAME=agent-orch-grafana
PG=agent-orch-postgres            # dev.sh's Postgres container
NET=agent-orch-evals
IMAGE=grafana/grafana-oss:13.0.2
PORT="${GRAFANA_PORT:-3002}"

if [ "${1:-}" = down ]; then
  docker rm -f "$NAME-renderer" >/dev/null 2>&1 || true
  docker rm -f "$NAME" >/dev/null 2>&1 && echo "stopped $NAME" || echo "$NAME is not running"
  exit 0
fi

ENV="$HERE/.env"
if [ ! -f "$ENV" ]; then
  umask 077
  { echo "GRAFANA_DB_PASSWORD=$(openssl rand -hex 24)"
    echo "GF_SECURITY_ADMIN_PASSWORD=$(openssl rand -hex 12)"; } > "$ENV"
  echo "wrote $ENV (passwords for Grafana's database role and its admin user)"
fi
# shellcheck disable=SC1090
. "$ENV"

docker inspect "$PG" >/dev/null 2>&1 || { echo "$PG is not running: start the stack (./dev.sh) first"; exit 1; }
docker start "$PG" >/dev/null

# The eval views must exist (migration 00005) before Grafana can use them.
if ! docker exec "$PG" psql -U postgres -Atc "SELECT to_regclass('evals_runs')" | grep -q evals_runs; then
  echo "evals_runs is missing: run 'cd backend && ./bin/orch admin migrate' first"; exit 1
fi

# A login role that can only read the evals_* objects.
docker exec -i "$PG" psql -U postgres -v ON_ERROR_STOP=1 -q -v pw="$GRAFANA_DB_PASSWORD" <<'SQL'
SELECT format('CREATE ROLE evals_grafana LOGIN PASSWORD %L IN ROLE evals_reader', :'pw')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'evals_grafana') \gexec
SELECT format('ALTER ROLE evals_grafana LOGIN PASSWORD %L', :'pw') \gexec
ALTER ROLE evals_grafana SET statement_timeout = '30s';
SQL

docker network inspect "$NET" >/dev/null 2>&1 || docker network create "$NET" >/dev/null
docker network connect "$NET" "$PG" 2>/dev/null || true

# Optional: PNG export of panels and dashboards (RENDERER=1 ./up.sh).
RENDER=()
docker rm -f "$NAME-renderer" >/dev/null 2>&1 || true
if [ "${RENDERER:-0}" = 1 ]; then
  grep -q '^RENDERER_TOKEN=' "$ENV" || echo "RENDERER_TOKEN=$(openssl rand -hex 24)" >> "$ENV"
  . "$ENV"
  docker run -d --name "$NAME-renderer" --restart unless-stopped --network "$NET" \
    -e AUTH_TOKEN="$RENDERER_TOKEN" grafana/grafana-image-renderer:latest >/dev/null
  RENDER=(-e GF_RENDERING_SERVER_URL="http://$NAME-renderer:8081/render"
          -e GF_RENDERING_CALLBACK_URL="http://$NAME:3000/"
          -e GF_RENDERING_RENDERER_TOKEN="$RENDERER_TOKEN")
fi

docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" --restart unless-stopped --network "$NET" \
  -p "127.0.0.1:$PORT:3000" \
  -v "$HERE/provisioning:/etc/grafana/provisioning:ro" \
  -v agent-orch-grafana-data:/var/lib/grafana \
  -e EVALS_DB_HOST="$PG:5432" -e EVALS_DB_NAME=postgres \
  -e GRAFANA_DB_PASSWORD="$GRAFANA_DB_PASSWORD" \
  -e GF_SECURITY_ADMIN_PASSWORD="$GF_SECURITY_ADMIN_PASSWORD" \
  -e GF_AUTH_ANONYMOUS_ENABLED=true -e GF_AUTH_ANONYMOUS_ORG_ROLE=Viewer \
  -e GF_USERS_DEFAULT_THEME=dark \
  -e GF_DASHBOARDS_DEFAULT_HOME_DASHBOARD_PATH=/etc/grafana/provisioning/dashboards/evals-overview.json \
  -e GF_ANALYTICS_REPORTING_ENABLED=false -e GF_ANALYTICS_CHECK_FOR_UPDATES=false \
  -e GF_NEWS_NEWS_FEED_ENABLED=false \
  "${RENDER[@]}" \
  "$IMAGE" >/dev/null

for _ in $(seq 60); do
  curl -sf "http://localhost:$PORT/api/health" >/dev/null && break
  sleep 1
done
curl -sf "http://localhost:$PORT/api/health" >/dev/null || { docker logs --tail 30 "$NAME"; exit 1; }
echo "Grafana: http://localhost:$PORT   (admin login: admin / see $ENV)"
