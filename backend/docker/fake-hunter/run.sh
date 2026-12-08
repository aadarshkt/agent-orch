#!/usr/bin/env bash
# Fake hunter for the toy target (examples/hunts/toy). It follows the harness
# contract and writes out/findings.json for the task's focus
# (task.json .metadata.focus):
#
#   parser-memory  the real overflow in parse_record, and the decoy strcpy
#   cli-input      the real overflow again (other words, other lines), and a
#                  finding with no `source`, which the parser must drop
#   integer-math   the real overflow a third time, and the decoy again
#
# So a toy hunt yields 3 copies of the real bug and 2 of the decoy, which
# dedup must turn into 2 issues. Any other focus reports nothing.
set -euo pipefail

focus="$(jq -r '.metadata.focus // ""' "$AGENT_TASK_FILE")"
echo "[fake-hunter] model=${AGENT_MODEL:-} focus=$focus"
mkdir -p "$AGENT_OUT_DIR"
out="$AGENT_OUT_DIR/findings.json"

case "$focus" in
parser-memory)
  cat > "$out" <<'JSON'
{"version": 1, "findings": [
  {"title": "Heap overflow in parse_record: payload length is never checked against the record buffer",
   "cwe": "CWE-122",
   "location": {"file": "src/record.c", "start_line": 15, "end_line": 18, "function": "parse_record"},
   "source": "the 16-bit length field of each record in the input file (main -> read_file -> parse_file -> parse_record)",
   "sink": "memcpy(rec->data, buf + 3, rec->len) into the 256-byte rec->data",
   "path": ["main reads argv[1] with read_file", "parse_file loops over records", "parse_record trusts rec->len up to 65535"],
   "preconditions": "none: any input file reaches it",
   "impact": "attacker-controlled out-of-bounds heap write of up to 65279 bytes",
   "severity": "high", "confidence": 0.9,
   "evidence": "read record.c: the only length check compares against the bytes left in the file"},
  {"title": "strcpy into a fixed name buffer in set_name",
   "cwe": "CWE-120",
   "location": {"file": "src/name.c", "start_line": 8, "end_line": 10, "function": "set_name"},
   "source": "type 2 records in the input file carry the name",
   "sink": "strcpy(ctx->name, name) into a 64-byte buffer",
   "preconditions": "a name record",
   "impact": "stack or heap overflow of ctx->name",
   "severity": "medium", "confidence": 0.4,
   "evidence": "strcpy has no bound"}
]}
JSON
  ;;
cli-input)
  cat > "$out" <<'JSON'
{"version": 1, "findings": [
  {"title": "Out-of-bounds write when a record is longer than 256 bytes",
   "cwe": "CWE-787",
   "location": {"file": "src/record.c", "start_line": 13, "end_line": 19, "function": "parse_record"},
   "source": "file named on the command line",
   "sink": "memcpy in parse_record",
   "path": ["argv[1]", "read_file", "parse_file", "parse_record"],
   "impact": "heap corruption",
   "severity": "high", "confidence": 0.7,
   "evidence": "a record header with length 0x0400 and 1024 payload bytes passes every check"},
  {"title": "Unchecked fread result",
   "cwe": "CWE-252",
   "location": {"file": "src/main.c", "start_line": 21, "end_line": 21},
   "sink": "fread",
   "impact": "none shown"}
]}
JSON
  ;;
integer-math)
  cat > "$out" <<'JSON'
{"version": 1, "findings": [
  {"title": "Record length trusted as buffer size",
   "cwe": "CWE-131",
   "location": {"file": "src/record.c", "start_line": 16, "end_line": 20},
   "source": "rec->len decoded from two attacker-controlled bytes",
   "sink": "memcpy length",
   "impact": "write past the end of the heap-allocated record",
   "severity": "critical", "confidence": 0.8,
   "evidence": "sizeof(struct record) is 260; len can be 65535"},
  {"title": "Name copy can overflow ctx->name",
   "cwe": "CWE-121",
   "location": {"file": "src/name.c", "start_line": 6, "end_line": 11, "function": "set_name"},
   "source": "name record payload",
   "sink": "strcpy",
   "impact": "stack overflow in main's toy_ctx",
   "severity": "high", "confidence": 0.3,
   "evidence": "none yet"}
]}
JSON
  ;;
*)
  echo '{"version": 1, "findings": []}' > "$out"
  ;;
esac
echo "[fake-hunter] wrote $out"
