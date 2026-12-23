#!/usr/bin/env bash
# The `gateway-only` sandbox network (BUILD_GUIDE step 8).
#
#   scripts/gateway-network.sh          create it (idempotent)
#   scripts/gateway-network.sh check    prove the gateway answers and the internet doesn't
#   scripts/gateway-network.sh remove   tear it down
#
# A `gateway-only` sandbox joins agent-orch-gateway, a Docker network created
# with --internal: Docker gives it no route out of the host, so the only thing
# a sandbox can reach is another container on it. The one container put there
# on purpose is a relay that forwards a single port to the gateway.
#
# Locally the gateway runs on the host (dev.sh), which an internal network
# can't reach, hence the relay: it sits on the internal network and on the
# default bridge, and forwards TCP 8020 to host.docker.internal:8020. In a
# deployment, attach the gateway container itself to the internal network
# instead (`docker network connect agent-orch-gateway <gateway>`) and drop
# the relay.
#
# The runner then needs:
#
#   GATEWAY_NETWORK=agent-orch-gateway
#   GATEWAY_URL=http://agent-orch-gateway-relay:8020
#
# Known gap: sandboxes on this network can reach each other. Per-trial
# networks would close it but don't scale to 1000 concurrent sandboxes
# (Docker runs out of address pools); gVisor (step 14) or host firewall rules
# are the next wall.
set -euo pipefail

NETWORK="${GATEWAY_NETWORK:-agent-orch-gateway}"
RELAY="${GATEWAY_RELAY:-agent-orch-gateway-relay}"
GATEWAY_PORT="${GATEWAY_PORT:-8020}"
RELAY_IMAGE="alpine/socat:1.8.0.3"
CHECK_IMAGE="curlimages/curl:8.11.1"

# The relay follows the same opt-out as the sandboxes (internal/sandbox/docker.go):
# the environment first, then backend/.env.
NNP="${SANDBOX_NO_NEW_PRIVILEGES:-}"
ENV_FILE="$(dirname "${BASH_SOURCE[0]}")/../.env"
if [ -z "$NNP" ] && [ -f "$ENV_FILE" ]; then
  NNP="$(sed -n 's/^SANDBOX_NO_NEW_PRIVILEGES=//p' "$ENV_FILE" | tail -1)"
fi
HARDENING=(--cap-drop=ALL)
[ "$NNP" = "false" ] || HARDENING+=(--security-opt=no-new-privileges)

create() {
  if ! docker network inspect "$NETWORK" >/dev/null 2>&1; then
    docker network create --internal --label orch.role=gateway-network "$NETWORK" >/dev/null
    echo "created internal network $NETWORK"
  fi
  # Status, not Running: a crash-looping relay still reports Running=true.
  if [ "$(docker inspect -f '{{.State.Status}}' "$RELAY" 2>/dev/null || true)" != "running" ]; then
    docker rm -f "$RELAY" >/dev/null 2>&1 || true
    # Hardened like a sandbox: it only shuffles bytes between two sockets.
    docker run -d --name "$RELAY" --restart unless-stopped \
      "${HARDENING[@]}" --read-only --pids-limit=64 --memory=64m \
      --add-host=host.docker.internal:host-gateway \
      --label orch.role=gateway-relay \
      "$RELAY_IMAGE" \
      "TCP-LISTEN:${GATEWAY_PORT},fork,reuseaddr" "TCP:host.docker.internal:${GATEWAY_PORT}" >/dev/null
    docker network connect "$NETWORK" "$RELAY"
    echo "started relay $RELAY -> host.docker.internal:${GATEWAY_PORT}"
  fi
  echo "GATEWAY_NETWORK=$NETWORK"
  echo "GATEWAY_URL=http://${RELAY}:${GATEWAY_PORT}"
}

check() {
  local probe=(docker run --rm --network "$NETWORK" --cap-drop=ALL "$CHECK_IMAGE" -sS --max-time 5)
  echo "gateway through the relay:"
  if "${probe[@]}" "http://${RELAY}:${GATEWAY_PORT}/health"; then
    echo
  else
    echo "  FAILED: is the gateway running on the host (port ${GATEWAY_PORT})?" >&2
    exit 1
  fi
  echo "the internet (must fail):"
  if "${probe[@]}" -o /dev/null https://example.com 2>/dev/null; then
    echo "  FAILED: a gateway-only sandbox reached example.com" >&2
    exit 1
  fi
  echo "  blocked, as it should be"
}

remove() {
  docker rm -f "$RELAY" >/dev/null 2>&1 || true
  docker network rm "$NETWORK" >/dev/null 2>&1 || true
  echo "removed $RELAY and $NETWORK"
}

case "${1:-create}" in
  create) create ;;
  check) check ;;
  remove) remove ;;
  *) echo "usage: $0 [create|check|remove]" >&2; exit 2 ;;
esac
