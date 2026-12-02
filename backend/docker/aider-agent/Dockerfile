# A real, open-source CLI agent (Aider, Apache-2.0) as a black-box harness.
#
# Build:  docker build -t agent-orch-aider:latest backend/docker/aider-agent
#
# It follows the harness contract in src/runner/contract.py: works in
# AGENT_REPO_DIR, uses AGENT_MODEL, and reaches models through the gateway
# base URLs the runner sets (aider's litellm honours OPENAI_API_BASE and
# ANTHROPIC_BASE_URL). The image carries Python and Node toolchains so most
# repos can be installed and tested; a repo needing more should use an image
# that extends this one.
FROM python:3.12-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends git nodejs npm \
 && rm -rf /var/lib/apt/lists/*

RUN pip install --no-cache-dir aider-chat

# The mounted repo is owned by the host user, not the container's root; without
# this git refuses to operate on it ("dubious ownership").
RUN git config --system --add safe.directory '*'

COPY run.sh /agent/run.sh
RUN chmod +x /agent/run.sh

WORKDIR /workspace
ENTRYPOINT ["/agent/run.sh"]
