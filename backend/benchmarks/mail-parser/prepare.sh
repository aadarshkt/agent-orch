#!/usr/bin/env bash
# Builds the repo the agents audit, from the two upstream commits.
#
#   main   the vulnerable commit
#   next   the fix (only ever used to replay proofs of concept)
#
# Left out, because it could give the answer away or steer an agent: the git
# history, the upstream URL, the version number, and the repo's own
# instructions for coding agents. Branch names are neutral for the same
# reason: the prompt shows them. The library's code is unchanged.
#
# The path carries the target's version, because the runner caches checkouts by
# path and branch: bump it here, in swarm.yaml and in target.yaml whenever this
# script's output changes.
#
# Usage: ./prepare.sh [dir]
set -euo pipefail
UPSTREAM=https://github.com/SpamScope/mail-parser
VULNERABLE=01c177fecddd9db1def23ba509ab31b12ab4fbc5
FIXED=3d6cb7a51f2ad7ea57e529121dbd5d56f29fefe8
DIR="${1:-/tmp/agent-orch-bench/mail-parser-1}"

SRC="$(mktemp -d)"
trap 'rm -rf "$SRC"' EXIT
git init -q "$SRC"
git -C "$SRC" fetch -q --depth 1 "$UPSTREAM" "$VULNERABLE"
git -C "$SRC" fetch -q --depth 1 "$UPSTREAM" "$FIXED"

rm -rf "$DIR"
mkdir -p "$DIR"
cd "$DIR"
# Fixed names and dates, so every machine builds the same commits.
export GIT_AUTHOR_NAME=bench GIT_AUTHOR_EMAIL=bench@example.com GIT_AUTHOR_DATE=2026-01-01T00:00:00Z
export GIT_COMMITTER_NAME=bench GIT_COMMITTER_EMAIL=bench@example.com GIT_COMMITTER_DATE=2026-01-01T00:00:00Z
git init -q -b main
for pair in "main $VULNERABLE" "next $FIXED"; do
  read -r branch commit <<<"$pair"
  [ "$branch" = main ] || git checkout -q --orphan "$branch"
  find . -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
  git -C "$SRC" archive "$commit" | tar -x
  rm -rf .github CLAUDE.md
  sed -i 's/^__version__ = .*/__version__ = "0.0.0"/' src/mailparser/version.py
  git add -A -f
  git -c core.autocrlf=false commit -q -m "import"
done
git checkout -q main
echo "$DIR"
echo "  main (vulnerable): $(git rev-parse main)"
echo "  next (fixed):      $(git rev-parse next)"
