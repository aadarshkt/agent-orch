#!/usr/bin/env bash
# Runs Command Code (commandcode.ai) once, headless, on the task prompt.
#
#   AGENT_MODEL      a Command Code model id, e.g. deepseek/deepseek-v4.1-flash (free
#                    models end in :free; `cmd --list-models` lists them)
#   CMD_MAX_TURNS    agent turns before it must stop (default 60)
#
# The CLI talks to Command Code's own API. COMMANDCODE_SANDBOX=true makes it
# honour COMMANDCODE_API_URL, which the harness contract points at the
# gateway; COMMAND_CODE_API_KEY is the per-trial gateway key, and the
# gateway swaps in the tenant's real Command Code key. So model calls are
# metered and traced like any other, and the real key never enters the
# sandbox.
#
# The full event stream (--output-format json, NDJSON) is kept as
# .harness/transcript.jsonl; the log gets one short line per event.
set -euo pipefail

: "${AGENT_PROMPT_FILE:?}" "${AGENT_REPO_DIR:?}" "${AGENT_OUT_DIR:?}" "${AGENT_MODEL:?}"
: "${COMMANDCODE_API_URL:?set by the harness contract}"
HARNESS_DIR="${AGENT_WORKSPACE:-/workspace}/.harness"
mkdir -p "$AGENT_OUT_DIR" "$HARNESS_DIR"
export HOME="${HOME:-/root}"
export COMMANDCODE_SANDBOX=true

echo "[commandcode] phase=${SWARM_PHASE:-?} model=$AGENT_MODEL turns=${CMD_MAX_TURNS:-60}"
cd "$AGENT_REPO_DIR"

# --yolo: headless runs refuse edits and shell commands without it; nobody
# is there to approve them, and the sandbox is the boundary.
# --add-dir: out/ is outside the repo, where the results go.
set +e
cmd -p "$(cat "$AGENT_PROMPT_FILE")" \
  --model "$AGENT_MODEL" \
  --max-turns "${CMD_MAX_TURNS:-60}" \
  --output-format json \
  --yolo --trust --skip-onboarding --no-auto-update --no-session \
  --add-dir "$AGENT_OUT_DIR" \
  | tee "$HARNESS_DIR/transcript.jsonl" \
  | python3 -u /agent/summarize.py
status=${PIPESTATUS[0]}
set -e
# Exit codes worth naming (cmd --help): 3 auth, 5 rate limited, 8 max turns,
# 10 out of credits.
echo "[commandcode] exited $status"

case "${SWARM_PHASE:-}" in
  discover) [ -f "$AGENT_OUT_DIR/findings.json" ] || { echo "[commandcode] no findings.json written"; exit 1; } ;;
  verify)   [ -f "$AGENT_OUT_DIR/poc/run.sh" ]   || { echo "[commandcode] no poc/run.sh written"; exit 1; } ;;
esac
exit "$status"
