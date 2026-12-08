# The toolchain hunt targets build on: clang with AddressSanitizer and
# UndefinedBehaviorSanitizer, the symbolizer that turns their reports into
# file:line frames, and the tools agents reach for (git, jq, python3).
#
# Build:  docker build -t agent-orch-hunt-base:latest backend/docker/hunt-base
FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      bash ca-certificates clang libclang-rt-dev llvm make git jq python3 \
 && rm -rf /var/lib/apt/lists/*
# Sanitizer reports are the PoC grader's evidence: symbolized frames, and an
# abort on the first UBSan error rather than a warning.
ENV ASAN_OPTIONS=symbolize=1:detect_leaks=0:abort_on_error=0 \
    UBSAN_OPTIONS=print_stacktrace=1:halt_on_error=1
WORKDIR /workspace
