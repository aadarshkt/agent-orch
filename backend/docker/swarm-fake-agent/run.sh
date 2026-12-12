#!/usr/bin/env bash
# Entry point: the phase comes from SWARM_PHASE, which the platform sets.
set -euo pipefail
echo "[swarm-fake] phase=${SWARM_PHASE:-?} model=${AGENT_MODEL:-none}"
exec python3 /agent/agent.py
