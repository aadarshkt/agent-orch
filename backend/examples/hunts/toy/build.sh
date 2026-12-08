#!/usr/bin/env bash
# Builds the toy hunt target from target/ and fix.patch:
#
#   toy.git              a bare repo with two commits: the vulnerable parser,
#                        then the fix. Fixed identities and dates make the
#                        commit ids the same on every machine, so hunt.yaml
#                        can name them.
#   target-toy:vuln      the vulnerable commit, built with ASan and UBSan
#   target-toy:fixed     the fix commit, built the same way
#   agent-orch-fake-hunter, agent-orch-fake-verifier
#                        the no-model agents the toy hunt runs
#
# Run from anywhere:  backend/examples/hunts/toy/build.sh
# PLATFORM (default: DOCKER_DEFAULT_PLATFORM from backend/.env) picks the
# image platform; it must match the runner's sandbox platform.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
backend="$(cd "$here/../../.." && pwd)"
repo="$here/toy.git"

if [[ -z "${PLATFORM:-}" && -f "$backend/.env" ]]; then
  PLATFORM="$(sed -n 's/^DOCKER_DEFAULT_PLATFORM=//p' "$backend/.env" | tail -n 1)"
fi
platform_args=()
[[ -n "${PLATFORM:-}" ]] && platform_args=(--platform "$PLATFORM")

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

export GIT_AUTHOR_NAME=toy GIT_AUTHOR_EMAIL=toy@example.invalid
export GIT_COMMITTER_NAME=toy GIT_COMMITTER_EMAIL=toy@example.invalid
gitc() { git -c commit.gpgsign=false -c core.hooksPath=/dev/null -C "$work/src" "$@"; }

mkdir -p "$work/src"
cp -R "$here/target/." "$work/src/"
gitc init -q
gitc symbolic-ref HEAD refs/heads/main
gitc add -A
GIT_AUTHOR_DATE=2026-01-01T00:00:00Z GIT_COMMITTER_DATE=2026-01-01T00:00:00Z \
  gitc commit -q -m "toyparse: a parser for TOY1 record files"
vuln="$(gitc rev-parse HEAD)"
gitc apply "$here/fix.patch"
gitc add -A
GIT_AUTHOR_DATE=2026-01-02T00:00:00Z GIT_COMMITTER_DATE=2026-01-02T00:00:00Z \
  gitc commit -q -m "record: refuse payloads longer than the record buffer"
fixed="$(gitc rev-parse HEAD)"

rm -rf "$repo"
git clone -q --bare "$work/src" "$repo"
# Lets a shallow fetch name the vulnerable commit by its id.
git -C "$repo" config uploadpack.allowAnySHA1InWant true

docker build -q -t agent-orch-hunt-base:latest "${platform_args[@]}" "$backend/docker/hunt-base" >/dev/null
for pair in "vuln:$vuln" "fixed:$fixed"; do
  tag="${pair%%:*}" sha="${pair#*:}"
  ctx="$work/ctx-$tag"
  mkdir -p "$ctx"
  git -C "$repo" archive "$sha" | tar -x -C "$ctx"
  cp "$here/Dockerfile" "$ctx/Dockerfile"
  docker build -q -t "target-toy:$tag" "${platform_args[@]}" "$ctx" >/dev/null
  echo "target-toy:$tag  $sha"
done
for agent in fake-hunter fake-verifier; do
  docker build -q -t "agent-orch-${agent}:latest" "${platform_args[@]}" "$backend/docker/$agent" >/dev/null
  echo "agent-orch-${agent}:latest"
done
echo "repo  $repo"
