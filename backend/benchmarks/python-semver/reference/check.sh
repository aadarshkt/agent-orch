#!/usr/bin/env bash
# Proves the target is sound: the reference PoC must work on every run at main
# and fail (exit 1, not crash) on every run at next. Offline, no model.
#
# Usage: ./check.sh [prepared repo] [runs]
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="${1:-/tmp/agent-orch-bench/python-semver-1}"
RUNS="${2:-5}"
IMAGE="${IMAGE:-agent-orch-commandcode:latest}"   # what the swarm replays in
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

run() { # branch n: the checkout goes in over stdin, so no mount is needed
  docker run --rm -i --network none --cap-drop=ALL --entrypoint sh "$IMAGE" -c \
    'mkdir /tmp/r && cd /tmp/r && tar -x --no-same-owner && python3 poc.py; echo "exit=$?"' \
    <"$TMP/$1.tar" >"$TMP/$1.$2" 2>&1
}
for branch in main next; do
  git -C "$REPO" archive "$branch" >"$TMP/$branch.tar"
  tar --owner=0 --group=0 --numeric-owner -rf "$TMP/$branch.tar" -C "$HERE" poc.py
  for n in $(seq "$RUNS"); do run "$branch" "$n" & done
  wait
done
bad=0
for pair in "main 0" "next 1"; do
  read -r branch want <<<"$pair"
  got=$(cat "$TMP/$branch".[0-9]* | grep -c "^exit=$want$" || true)
  echo "$branch: $got of $RUNS runs exited $want"
  [ "$got" = "$RUNS" ] || { bad=1; cat "$TMP/$branch.1"; }
done
exit $bad
