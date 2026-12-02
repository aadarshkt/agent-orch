#!/usr/bin/env bash
# Fake harness for exercising the platform end to end without a model. It
# follows the harness contract (src/runner/contract.py): reads the task, writes
# out/answer.txt. TEST_AGENT_EXIT makes it fail with that code;
# TEST_AGENT_SLEEP makes it hang (for timeout tests).
set -euo pipefail

echo "[test-agent] workspace = $AGENT_WORKSPACE"
echo "[test-agent] model     = ${AGENT_MODEL:-<none>}"
if [ -f "$AGENT_PROMPT_FILE" ]; then
  echo "[test-agent] prompt:"
  cat "$AGENT_PROMPT_FILE"
fi
if [ -d "$AGENT_REPO_DIR" ]; then
  echo "[test-agent] repo:"
  ls "$AGENT_REPO_DIR" | head -n 20 | sed 's/^/  /'
fi

[ -n "${TEST_AGENT_SLEEP:-}" ] && sleep "$TEST_AGENT_SLEEP"

mkdir -p "$AGENT_OUT_DIR"
echo "hello from ${AGENT_MODEL:-test-agent}" > "$AGENT_OUT_DIR/answer.txt"
echo "[test-agent] wrote $AGENT_OUT_DIR/answer.txt"

exit "${TEST_AGENT_EXIT:-0}"
