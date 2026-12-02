#!/usr/bin/env bash
# Headless Aider: apply the node prompt to the mounted working clone,
# non-interactively, then exit. The diff is left in the tree for graders.
set -euo pipefail

# If a custom command was passed to the entrypoint, execute it directly
if [ "$#" -gt 0 ]; then
  exec "$@"
fi

PROMPT="$(cat "${AGENT_PROMPT_FILE:-}" 2>/dev/null || true)"
if [ -z "$PROMPT" ]; then
  PROMPT="${AIDER_MESSAGE:-Create a file NOTES.md describing this repository.}"
fi

if [ ! -d "${AGENT_REPO_DIR:-}" ]; then
  echo "[aider] no task repo at ${AGENT_REPO_DIR:-<unset>}" >&2
  exit 1
fi

cd "$AGENT_REPO_DIR"
echo "[aider] repo=${PWD}"
echo "[aider] prompt=${PROMPT:0:120}..."

MODEL_ARGS=()
if [ -n "${AGENT_MODEL:-${AIDER_MODEL:-}}" ]; then
  MODEL_ARGS=(--model "${AGENT_MODEL:-$AIDER_MODEL}")
fi

# --message: one-shot instruction; --yes: no confirmation prompts;
# --no-auto-commits: keep the diff in the tree for graders to inspect.
aider --message "$PROMPT" --yes --no-auto-commits --no-check-update "${MODEL_ARGS[@]}"
