# Claude Code, headless, as a black-box swarm agent.
#
# Build:  docker build -t agent-orch-claude-code:latest backend/docker/claude-code-agent
#
# It follows the harness contract (internal/runner/contract.go): reads the
# prompt from AGENT_PROMPT_FILE, works in AGENT_REPO_DIR, uses AGENT_MODEL,
# and reaches the model only through ANTHROPIC_BASE_URL (the platform's
# gateway) with the per-trial key in ANTHROPIC_API_KEY. The swarm prompts
# tell it what to write to out/ (findings.json, poc/run.sh).
#
# The image is also the replay environment for its PoCs, so it carries
# Python and pytest. A target with dependencies needs an image that extends
# this one and installs them (the sandbox can't reach a package index):
#
#   FROM agent-orch-claude-code:latest
#   COPY requirements.txt /tmp/ && RUN pip install -r /tmp/requirements.txt
FROM python:3.12-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends bash ca-certificates curl git nodejs npm ripgrep \
 && rm -rf /var/lib/apt/lists/*

RUN npm install -g @anthropic-ai/claude-code && npm cache clean --force
RUN pip install --no-cache-dir pytest

# The mounted repo is owned by the host user; without this git refuses it.
RUN git config --system --add safe.directory '*'

# No traffic but model calls (the sandbox only reaches the gateway anyway),
# and permission prompts off: nobody is there to answer them, and the
# sandbox is the boundary. IS_SANDBOX lets that run as root.
ENV DISABLE_AUTOUPDATER=1 \
    DISABLE_TELEMETRY=1 \
    DISABLE_ERROR_REPORTING=1 \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 \
    IS_SANDBOX=1

COPY run.sh /agent/run.sh
RUN chmod +x /agent/run.sh
WORKDIR /workspace
ENTRYPOINT ["/agent/run.sh"]
