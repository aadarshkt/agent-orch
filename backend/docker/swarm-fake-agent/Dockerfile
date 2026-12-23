# A deterministic, model-free swarm agent for testing the swarm pipeline end
# to end without spending anything. It follows the swarm contract
# (internal/swarm): discovery writes out/findings.json from simple pattern
# matching, verification writes out/poc/run.sh, and the image doubles as the
# replay environment (Python 3 + bash).
#
# Build:  docker build -t agent-orch-swarm-fake:latest backend/docker/swarm-fake-agent
# Debian slim already has bash, which PoC scripts are run with.
FROM python:3.12-slim
COPY run.sh agent.py /agent/
RUN chmod +x /agent/run.sh
WORKDIR /workspace
ENTRYPOINT ["/agent/run.sh"]
