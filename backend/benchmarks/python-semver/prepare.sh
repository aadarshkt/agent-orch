#!/usr/bin/env bash
# Builds the repo the agents audit, from the two upstream commits.
#   main   the vulnerable commit
#   next   the fix (only used to replay proofs of concept)
# Left out: git history, upstream URL, version number and repo agent
# instructions (none here, but .github is removed anyway). The library's
# code is unchanged. Bump the path, swarm.yaml and target.yaml together when
# this script's output changes.
#   ./prepare.sh [dir]
set -euo pipefail
UPSTREAM=https://github.com/python-semver/python-semver
VULNERABLE=a4b7d337b1eb699ad4bad532a4b3fc68f8ec2408
FIXED=fbf1e8f21c050256579de9199e53b6807e49014a
DIR="${1:-/tmp/agent-orch-bench/python-semver-1}"

SRC="$(mktemp -d)"; trap 'rm -rf "$SRC"' EXIT
git init -q "$SRC"
git -C "$SRC" fetch -q --depth 1 "$UPSTREAM" "$VULNERABLE"
git -C "$SRC" fetch -q --depth 1 "$UPSTREAM" "$FIXED"

rm -rf "$DIR"; mkdir -p "$DIR"; cd "$DIR"
export GIT_AUTHOR_NAME=bench GIT_AUTHOR_EMAIL=bench@example.com GIT_AUTHOR_DATE=2026-01-01T00:00:00Z
export GIT_COMMITTER_NAME=bench GIT_COMMITTER_EMAIL=bench@example.com GIT_COMMITTER_DATE=2026-01-01T00:00:00Z
git init -q -b main
for pair in "main $VULNERABLE" "next $FIXED"; do
  read -r branch commit <<<"$pair"
  [ "$branch" = main ] || git checkout -q --orphan "$branch"
  find . -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
  git -C "$SRC" archive "$commit" | tar -x
  rm -rf .github
  [ -f src/semver/__about__.py ] && sed -i 's/^__version__ = .*/__version__ = "0.0.0"/' src/semver/__about__.py
  git add -A -f
  git -c core.autocrlf=false commit -q -m "import"
done
git checkout -q main
echo "$DIR"
echo "  main (vulnerable): $(git rev-parse main)"
echo "  next (fixed):      $(git rev-parse next)"
