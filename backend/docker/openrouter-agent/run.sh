#!/usr/bin/env bash
# Minimal OpenRouter CLI agent. Reads the node prompt (and a short summary of
# any mounted repos), calls OpenRouter chat completions, and writes the reply
# to OPENROUTER_OUTPUT so the workflow can collect it as an artifact.
#
#   OPENROUTER_OUTPUT      output path relative to the workspace
#                          (default: ai_review/report.md)
#   OPENROUTER_MAX_TOKENS  completion budget (default: 2048)
#   OPENROUTER_MODEL       one model id, or a comma-separated fallback list
#                          (tried in order; moves on after rate limits/errors)
#
# Non-markdown outputs (e.g. src/app.py) have a wrapping ``` fence stripped, so
# a "write the code" stage produces a source file rather than a fenced block.
set -euo pipefail

MODEL="${OPENROUTER_MODEL:-nvidia/nemotron-3-ultra-550b-a55b:free,nvidia/nemotron-3.5-lightning:free,baidu/ernie-5.5-flash-preview:free}"
OUTPUT="${OPENROUTER_OUTPUT:-ai_review/report.md}"
MAX_TOKENS="${OPENROUTER_MAX_TOKENS:-2048}"

PROMPT=""
if [ -n "${AGENT_PROMPT_FILE:-}" ] && [ -f "$AGENT_PROMPT_FILE" ]; then
  PROMPT="$(cat "$AGENT_PROMPT_FILE")"
fi
if [ -z "$PROMPT" ]; then
  PROMPT="${OPENROUTER_PROMPT:-Summarize what this workspace contains, in markdown.}"
fi

# Give the model a little context about mounted repos, if any.
CONTEXT=""
if [ -d "${AGENT_REPOS_DIR:-}" ]; then
  CONTEXT="$(cd "$AGENT_REPOS_DIR" && for d in */; do
    [ -d "$d" ] && printf -- '- %s: %s\n' "$d" "$(ls "$d" 2>/dev/null | head -n 20 | tr '\n' ' ')"
  done)"
fi

# Include any upstream artifacts handed off by previous nodes.
UPSTREAM=""
if [ -d "${AGENT_CONTEXT_DIR:-}/upstream" ]; then
  UPSTREAM="$(find "$AGENT_CONTEXT_DIR/upstream" -type f -size -100k 2>/dev/null | head -n 20 | while IFS= read -r f; do
    printf '\n--- %s ---\n' "$f"
    head -c 4000 "$f"
  done)"
fi

export OPENROUTER_MODEL="$MODEL"
export OPENROUTER_OUTPUT="$OUTPUT"
export OPENROUTER_MAX_TOKENS="$MAX_TOKENS"
export AGENT_PROMPT="$PROMPT"
export AGENT_CONTEXT_SUMMARY="$CONTEXT"
export AGENT_UPSTREAM="$UPSTREAM"

python3 - <<'PY'
import json
import os
import sys
import time
import urllib.error
import urllib.request

key = os.environ.get("OPENROUTER_API_KEY", "").strip()
if not key:
    sys.exit("OPENROUTER_API_KEY is not set")

models = [m.strip() for m in os.environ["OPENROUTER_MODEL"].split(",") if m.strip()]
model = models[0]
content = os.environ["AGENT_PROMPT"]
context = os.environ.get("AGENT_CONTEXT_SUMMARY", "")
upstream = os.environ.get("AGENT_UPSTREAM", "")
if context.strip():
    content = f"{content}\n\nWorkspace context:\n{context}"
if upstream.strip():
    content = f"{content}\n\nUpstream artifacts from previous nodes:\n{upstream}"

max_tokens = int(os.environ.get("OPENROUTER_MAX_TOKENS", "2048"))

# Free models fail often (429 rate limits, upstream 5xx, timeouts, a model
# being pulled). Fallback is done here rather than via OpenRouter's `models`
# param, which caps the list at 3 and keeps retrying a failing provider.
# Each model gets ATTEMPTS tries before moving on to the next one.
ATTEMPTS = 2
RETRYABLE = {408, 429, 500, 502, 503, 504}
# A reply this short is never a real answer (free models sometimes return a
# stray token or two), so it is retried like an empty one rather than written.
MIN_CHARS = int(os.environ.get("OPENROUTER_MIN_CHARS", "20"))


def call(model_id):
    body = json.dumps({
        "model": model_id,
        "messages": [{"role": "user", "content": content}],
        "max_tokens": max_tokens,
    }).encode()
    req = urllib.request.Request(
        "https://openrouter.ai/api/v1/chat/completions",
        data=body,
        headers={"Authorization": f"Bearer {key}", "Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=180) as resp:
        return json.load(resp)


def reply_text(data):
    msg = (data.get("choices") or [{}])[0].get("message") or {}
    # Reasoning models may put the answer in `reasoning` and leave `content` null.
    return (msg.get("content") or msg.get("reasoning") or "").strip()


def finish_reason(data):
    return (data.get("choices") or [{}])[0].get("finish_reason")


def describe(model_id, data, text):
    usage = data.get("usage") or {}
    return (
        f"model={data.get('model') or model_id} finish={finish_reason(data)} "
        f"prompt_chars={len(content)} reply_chars={len(text)} "
        f"prompt_tokens={usage.get('prompt_tokens')} completion_tokens={usage.get('completion_tokens')}"
    )


print(f"[openrouter-agent] prompt_chars={len(content)} models={','.join(models)}", flush=True)

data, text, errors = None, "", []
for model in models:
    for attempt in range(1, ATTEMPTS + 1):
        try:
            data = call(model)
            text = reply_text(data)
            print(f"[openrouter-agent] reply {describe(model, data, text)}", flush=True)
            if finish_reason(data) == "length":
                reason = f"reply truncated at max_tokens={max_tokens}"
            elif len(text) < MIN_CHARS:
                reason = f"reply too short ({len(text)} chars): {text[:40]!r}"
            else:
                break
            text = ""
            retry = True
        except urllib.error.HTTPError as e:
            reason = f"HTTP {e.code}: {e.read().decode(errors='replace')[:200]}"
            # 400/403/404 (bad or unavailable model id) won't fix themselves.
            retry = e.code in RETRYABLE
        except (urllib.error.URLError, TimeoutError, OSError) as e:
            reason = f"network error: {e}"
            retry = True
        errors.append(f"{model}: {reason}")
        if not retry or attempt == ATTEMPTS:
            print(f"[openrouter-agent] {model} failed ({reason[:120]}), trying next model", flush=True)
            break
        print(f"[openrouter-agent] {model} {reason[:120]}, retrying in 5s", flush=True)
        time.sleep(5)
    if text:
        break

if not text:
    sys.exit("OpenRouter: every model failed:\n" + "\n".join(errors))

usage = data.get("usage") or {}
model = data.get("model") or model  # the model that actually answered
output = os.environ.get("OPENROUTER_OUTPUT", "ai_review/report.md")
out_path = os.path.join(os.environ.get("AGENT_WORKSPACE", "/workspace"), output)
is_markdown = output.endswith((".md", ".markdown"))


def strip_fence(value):
    """Drop a wrapping ``` fence so non-markdown outputs are clean source."""
    lines = value.splitlines()
    if lines and lines[0].lstrip().startswith("```"):
        lines = lines[1:]
        while lines and not lines[-1].strip():
            lines.pop()
        if lines and lines[-1].strip().startswith("```"):
            lines.pop()
    return "\n".join(lines).rstrip() + "\n"


if not is_markdown:
    text = strip_fence(text)

payload = f"# OpenRouter agent report\n\nModel: {model}\n\n{text}\n" if is_markdown else text

os.makedirs(os.path.dirname(out_path) or ".", exist_ok=True)
with open(out_path, "w", encoding="utf-8") as f:
    f.write(payload)

print(f"[openrouter-agent] model={model} cost={usage.get('cost')} tokens={usage.get('total_tokens')}")
print(text)
PY

echo "[openrouter-agent] wrote $OUTPUT"
