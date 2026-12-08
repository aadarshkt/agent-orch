#!/usr/bin/env bash
# Fake verifier for the toy target (examples/hunts/toy). It reads the issue
# from task.json (.metadata.issue) and writes out/poc/:
#
#   parse_record (or src/record.c)  a record claiming 1024 payload bytes,
#                                   which overflows the 256-byte buffer
#   anything else                   a well-formed file with a short name,
#                                   which triggers nothing: the PoC grader
#                                   must reject it
#
# FAKE_VERIFIER_VERDICT=no writes out/verdict.json saying the claim doesn't
# reproduce, instead of a PoC.
set -euo pipefail

function="$(jq -r '.metadata.issue.location.function // ""' "$AGENT_TASK_FILE")"
file="$(jq -r '.metadata.issue.location.file // ""' "$AGENT_TASK_FILE")"
echo "[fake-verifier] model=${AGENT_MODEL:-} issue=$file:$function"
mkdir -p "$AGENT_OUT_DIR/poc"

if [[ "${FAKE_VERIFIER_VERDICT:-}" == "no" ]]; then
  echo '{"reproducible": false, "reason": "fake verifier told to refuse"}' > "$AGENT_OUT_DIR/verdict.json"
  exit 0
fi

input="$AGENT_OUT_DIR/poc/input.toy"
if [[ "$function" == "parse_record" || "$file" == "src/record.c" ]]; then
  # TOY1, then a type 1 record: length 0x0400 (little-endian), 1024 bytes.
  { printf 'TOY1\001\000\004'; head -c 1024 /dev/zero | tr '\0' 'A'; } > "$input"
  expect="heap-buffer-overflow in parse_record"
else
  # TOY1, then a type 2 record naming the file "alice".
  printf 'TOY1\002\005\000alice' > "$input"
  expect="overflow of ctx->name"
fi
jq -n --arg expect "$expect" '{entrypoint: "toyparse", input: "input.toy", expect: $expect}' \
  > "$AGENT_OUT_DIR/poc/poc.json"
echo "[fake-verifier] wrote $AGENT_OUT_DIR/poc"
