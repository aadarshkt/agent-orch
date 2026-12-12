"""Turns Command Code's --output-format json (NDJSON) into one short log line
per message, tool call and result."""
import json
import sys

for line in sys.stdin:
    try:
        ev = json.loads(line)
    except ValueError:
        print(line.rstrip()[:300], flush=True)
        continue
    if ev.get("type") == "result":
        u = ev.get("usage") or {}
        print("[result]", ev.get("subtype"), "stop=%s" % ev.get("stopReason"),
              "tokens in=%s out=%s cached=%s" % (u.get("inputTokens"), u.get("outputTokens"), u.get("cacheReadTokens")),
              flush=True)
        continue
    inner = ev.get("event") or {}
    kind = inner.get("type")
    if kind == "message_end":
        for part in inner.get("content") or []:
            if part.get("type") == "text" and (part.get("text") or "").strip():
                print("[say]", part["text"].strip().replace("\n", " ")[:300], flush=True)
            elif part.get("type") == "tool_use":
                print("[tool]", part.get("name"), json.dumps(part.get("input"))[:240], flush=True)
    elif kind in ("error", "run_error"):
        print("[error]", json.dumps(inner)[:400], flush=True)
