# opencode (opencode.ai), headless, as a black-box agent. Its free OpenCode
# Zen models (opencode/big-pickle, opencode/*-free) need no account and no
# key; OpenRouter and Anthropic models use the tenant's keys.
#
# Build:  docker build -t agent-orch-opencode:latest backend/docker/opencode-agent
#
# It follows the harness contract (internal/runner/contract.go): reads the
# prompt from AGENT_PROMPT_FILE, works in AGENT_REPO_DIR, uses AGENT_MODEL,
# and reaches models only through the gateway (OPENCODE_BASE_URL and the
# other *_BASE_URL variables) with the per-trial key. run.sh writes the
# opencode config that points every provider there.
#
# Like the Claude Code image, this is also the replay environment for its
# PoCs: Python and pytest are here. A target with dependencies needs an
# image that extends this one and installs them.
FROM node:22-slim AS node

FROM python:3.12-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends bash ca-certificates curl git ripgrep \
 && rm -rf /var/lib/apt/lists/*

# Node 22 from the official image (Debian's is older than the CLIs want).
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm

# Pinned: the version run.sh was written and tested against.
ARG OPENCODE_VERSION=1.19.6
RUN npm install -g "opencode-ai@${OPENCODE_VERSION}" && npm cache clean --force \
 && opencode --version
RUN pip install --no-cache-dir pytest

# The mounted repo is owned by the host user; without this git refuses it.
RUN git config --system --add safe.directory '*'

# No traffic but model calls: no catalog refresh from models.dev (the
# built-in catalog is used, and run.sh registers the chosen model), no
# self-update, no LSP downloads, no reading of ~/.claude.
ENV OPENCODE_DISABLE_MODELS_FETCH=1 \
    OPENCODE_DISABLE_AUTOUPDATE=1 \
    OPENCODE_DISABLE_LSP_DOWNLOAD=1 \
    OPENCODE_DISABLE_CLAUDE_CODE=1

COPY run.sh config.py summarize.py /agent/
RUN chmod +x /agent/run.sh
WORKDIR /workspace
ENTRYPOINT ["/agent/run.sh"]
