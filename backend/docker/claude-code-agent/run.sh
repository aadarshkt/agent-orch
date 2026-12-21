#!/usr/bin/env bash
# Runs Claude Code once, headless, on the task prompt.
#
#   CLAUDE_MAX_TURNS   agent turns before it must stop (default 60)
#
# The full transcript (stream-json) is kept as .harness/transcript.jsonl; the log
# gets one short line per event.
set -euo pipefail

: "${AGENT_PROMPT_FILE:?}" "${AGENT_REPO_DIR:?}" "${AGENT_OUT_DIR:?}" "${AGENT_MODEL:?}"
HARNESS_DIR="${AGENT_WORKSPACE:-/workspace}/.harness"
mkdir -p "$AGENT_OUT_DIR" "$HARNESS_DIR"
export HOME="${HOME:-/root}"
cd "$AGENT_REPO_DIR"

echo "[claude-code] phase=${SWARM_PHASE:-?} model=$AGENT_MODEL turns=${CLAUDE_MAX_TURNS:-60}"

set +e
claude -p "$(cat "$AGENT_PROMPT_FILE")" \
  --model "$AGENT_MODEL" \
  --max-turns "${CLAUDE_MAX_TURNS:-60}" \
  --output-format stream-json --verbose \
  --dangerously-skip-permissions \
  | tee "$HARNESS_DIR/transcript.jsonl" \
  | python3 -c '
import json, sys
for line in sys.stdin:
    try:
        ev = json.loads(line)
    except ValueError:
        print(line.rstrip()[:300], flush=True); continue
    kind = ev.get("type")
    if kind == "assistant":
        for part in ev.get("message", {}).get("content", []):
            if part.get("type") == "text":
                print("[say]", part["text"].strip().replace("\n", " ")[:300], flush=True)
            elif part.get("type") == "tool_use":
                print("[tool]", part.get("name"), json.dumps(part.get("input"))[:240], flush=True)
    elif kind == "result":
        print("[result]", ev.get("subtype"), "turns=%s" % ev.get("num_turns"), "cost=%s" % ev.get("total_cost_usd"), flush=True)
'
status=${PIPESTATUS[0]}
set -e
echo "[claude-code] exited $status"

case "${SWARM_PHASE:-}" in
  discover) [ -f "$AGENT_OUT_DIR/findings.json" ] || { echo "[claude-code] no findings.json written"; exit 1; } ;;
  verify)   [ -f "$AGENT_OUT_DIR/poc/run.sh" ]   || { echo "[claude-code] no poc/run.sh written"; exit 1; } ;;
esac
exit "$status"
