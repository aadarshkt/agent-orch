"""Turns opencode's --format json events into one short log line each."""
import json, sys
tokens = {"input": 0, "output": 0}
for line in sys.stdin:
    try:
        ev = json.loads(line)
    except ValueError:
        print(line.rstrip()[:300], flush=True); continue
    kind, part = ev.get("type"), ev.get("part") or {}
    if kind == "text":
        print("[say]", (part.get("text") or "").strip().replace("\n", " ")[:300], flush=True)
    elif kind == "tool_use":
        state = part.get("state") or {}
        print("[tool]", part.get("tool"), json.dumps(state.get("input"))[:240], flush=True)
    elif kind == "step_finish":
        t = part.get("tokens") or {}
        tokens["input"] += t.get("input") or 0
        tokens["output"] += t.get("output") or 0
    elif kind == "error":
        print("[error]", json.dumps(ev.get("error"))[:400], flush=True)
print("[result] tokens in=%(input)d out=%(output)d" % tokens, flush=True)
