#!/usr/bin/env bash
# Runs opencode once, headless, on the task prompt.
#
#   AGENT_MODEL   provider/model, as opencode names it:
#                   opencode/big-pickle              OpenCode Zen, free, no key
#                   opencode/<id>-free               other free Zen models
#                   openrouter/<vendor>/<id>:free    OpenRouter (tenant key)
#                   anthropic/claude-sonnet-5-5      Anthropic (tenant key)
#                 A bare id means opencode/<id>.
#
# Every provider opencode is given points at the gateway (the contract's
# *_BASE_URL variables), with the per-trial gateway key; the gateway swaps
# in the tenant's real key (for free Zen models, the key "public"). The
# model is also registered in the config, so a model newer than opencode's
# built-in catalog still works (the sandbox can't fetch the live one).
#
# The full event stream (--format json) is kept as .harness/transcript.jsonl;
# the log gets one short line per event.
set -euo pipefail

: "${AGENT_PROMPT_FILE:?}" "${AGENT_REPO_DIR:?}" "${AGENT_OUT_DIR:?}" "${AGENT_MODEL:?}"
: "${OPENCODE_BASE_URL:?set by the harness contract}"
HARNESS_DIR="${AGENT_WORKSPACE:-/workspace}/.harness"
mkdir -p "$AGENT_OUT_DIR" "$HARNESS_DIR"
export HOME="${HOME:-/root}"

MODEL="$AGENT_MODEL"
[[ "$MODEL" == */* ]] || MODEL="opencode/$MODEL"
export MODEL

# Config through the environment (config.py), so every value is quoted right.
OPENCODE_CONFIG_CONTENT="$(python3 /agent/config.py)"
export OPENCODE_CONFIG_CONTENT

echo "[opencode] phase=${SWARM_PHASE:-?} model=$MODEL"
cd "$AGENT_REPO_DIR"

set +e
opencode run --auto --format json -m "$MODEL" "$(cat "$AGENT_PROMPT_FILE")" \
  | tee "$HARNESS_DIR/transcript.jsonl" \
  | python3 -u /agent/summarize.py
status=${PIPESTATUS[0]}
set -e
echo "[opencode] exited $status"

case "${SWARM_PHASE:-}" in
  discover) [ -f "$AGENT_OUT_DIR/findings.json" ] || { echo "[opencode] no findings.json written"; exit 1; } ;;
  verify)   [ -f "$AGENT_OUT_DIR/poc/run.sh" ]   || { echo "[opencode] no poc/run.sh written"; exit 1; } ;;
esac
exit "$status"
