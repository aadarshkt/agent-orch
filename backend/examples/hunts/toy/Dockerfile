# The toy target at one commit, built with sanitizers. build.sh builds it
# twice: target-toy:vuln (the vulnerable commit) and target-toy:fixed (the
# fix). Only the PoC grader may use :fixed.
FROM agent-orch-hunt-base:latest
COPY . /src/toy
RUN make -C /src/toy CC=clang \
      CFLAGS="-O1 -g -fno-omit-frame-pointer -fsanitize=address,undefined" \
 && install -D /src/toy/toyparse /opt/target/bin/toyparse \
 && rm /src/toy/toyparse
WORKDIR /workspace
