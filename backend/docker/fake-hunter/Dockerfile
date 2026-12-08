# A hunter with no model: canned findings for the toy target, chosen by the
# task's focus. For running the hunt pipeline end to end for free.
#
# Build:  docker build -t agent-orch-fake-hunter:latest backend/docker/fake-hunter
FROM alpine:3.20
RUN apk add --no-cache bash jq
COPY run.sh /agent/run.sh
RUN chmod +x /agent/run.sh
WORKDIR /workspace
ENTRYPOINT ["/agent/run.sh"]
