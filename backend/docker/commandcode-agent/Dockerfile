# Command Code (commandcode.ai), headless, as a black-box agent. Its free
# models (ids ending in :free) need a Command Code account with $1 of credits; its key is stored
# as the tenant secret COMMAND_CODE_API_KEY; the gateway holds it, the
# sandbox never sees it.
#
# Build:  docker build -t agent-orch-commandcode:latest backend/docker/commandcode-agent
#
# It follows the harness contract (internal/runner/contract.go): reads the
# prompt from AGENT_PROMPT_FILE, works in AGENT_REPO_DIR, uses AGENT_MODEL,
# and reaches Command Code only through the gateway (COMMANDCODE_API_URL).
#
# Also the replay environment for its PoCs: Python and pytest are here.
FROM node:22-slim AS node

FROM python:3.12-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends bash ca-certificates curl git ripgrep \
 && rm -rf /var/lib/apt/lists/*

# Node 22 from the official image: the CLI needs >= 22.
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm

# Pinned: the version run.sh was written and tested against
# (COMMANDCODE_SANDBOX/COMMANDCODE_API_URL are what its API client reads).
ARG COMMANDCODE_VERSION=1.96.1
RUN npm install -g "command-code@${COMMANDCODE_VERSION}" && npm cache clean --force \
 && cmd --version
RUN pip install --no-cache-dir pytest

# The mounted repo is owned by the host user; without this git refuses it.
RUN git config --system --add safe.directory '*'

# No traffic but model calls: the built-in model catalog, no notices, no
# update checks, no telemetry.
ENV CMD_DISABLE_REMOTE_MODEL_CATALOG=1 \
    CMD_DISABLE_NOTICES=1 \
    COMMANDCODE_SKIP_UPDATES=1 \
    DO_NOT_TRACK=1

COPY run.sh summarize.py /agent/
RUN chmod +x /agent/run.sh
WORKDIR /workspace
ENTRYPOINT ["/agent/run.sh"]
