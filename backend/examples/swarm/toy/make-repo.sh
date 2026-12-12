#!/usr/bin/env bash
# Builds the toy target: a tiny Python package with one real vulnerability
# and two look-alikes, as a local git repo with two branches.
#
#   vulnerable  read_file() joins a caller-supplied name onto its base
#               directory without checking it (path traversal, CWE-22)
#   fixed       read_file() resolves the path and refuses names that leave
#               the base directory
#
# The look-alikes (a safe os.path.join in paths.py, ast.literal_eval in
# settings.py) are what a pattern-matching agent reports as false positives,
# so a run shows the pipeline telling them apart.
#
# Usage: ./make-repo.sh [dir]   (default /tmp/agent-orch-toy-repo)
set -euo pipefail
DIR="${1:-/tmp/agent-orch-toy-repo}"
rm -rf "$DIR"
mkdir -p "$DIR/toyfiles"
cd "$DIR"
export GIT_AUTHOR_NAME=toy GIT_AUTHOR_EMAIL=toy@example.com GIT_COMMITTER_NAME=toy GIT_COMMITTER_EMAIL=toy@example.com

git init -q -b vulnerable
cat > toyfiles/__init__.py <<'PY'
"""toyfiles: serve files from a directory."""
PY
cat > toyfiles/store.py <<'PY'
import os


def read_file(base, name):
    """Return the contents of the file `name` inside directory `base`."""
    path = os.path.join(base, name)
    with open(path, encoding="utf-8") as f:
        return f.read()
PY
cat > toyfiles/paths.py <<'PY'
import hashlib
import os


def cache_path(cache_dir, key):
    """Where the cache entry for `key` lives. The key is hashed, so it can't
    point anywhere else."""
    return os.path.join(cache_dir, hashlib.sha256(key.encode()).hexdigest())
PY
cat > toyfiles/settings.py <<'PY'
import ast


def parse_value(text):
    """Parse a settings value such as "42", "'name'" or "[1, 2]".
    literal_eval only accepts literals, never calls."""
    return ast.literal_eval(text)
PY
cat > README.md <<'MD'
# toyfiles

A deliberately vulnerable toy package used to test agent-orch's security swarm.
MD
git add .
git commit -q -m "toyfiles: read files from a directory"

git checkout -q -b fixed
cat > toyfiles/store.py <<'PY'
import os


def read_file(base, name):
    """Return the contents of the file `name` inside directory `base`."""
    root = os.path.realpath(base)
    path = os.path.realpath(os.path.join(root, name))
    if not path.startswith(root + os.sep):
        raise ValueError(f"{name!r} is outside {base!r}")
    with open(path, encoding="utf-8") as f:
        return f.read()
PY
git commit -q -am "store: refuse names that leave the base directory"
git checkout -q vulnerable

echo "toy repo ready at $DIR"
echo "  vulnerable: $(git rev-parse --short vulnerable)"
echo "  fixed:      $(git rev-parse --short fixed)"
