# A verifier with no model: writes a PoC for the toy target's real bug and a
# harmless one for anything else. For running the hunt pipeline for free.
#
# Build:  docker build -t agent-orch-fake-verifier:latest backend/docker/fake-verifier
FROM alpine:3.20
RUN apk add --no-cache bash jq
COPY run.sh /agent/run.sh
RUN chmod +x /agent/run.sh
WORKDIR /workspace
ENTRYPOINT ["/agent/run.sh"]
