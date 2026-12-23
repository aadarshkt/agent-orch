A security audit of the repository at /workspace/repo (checked out at
`{{.Commit}}`) reported the possible vulnerability below.
{{- if gt .Reports 1}} {{.Reports}} independent agents reported it.{{end}}

```json
{{.FindingJSON}}
```

Your job is to settle whether it is real by writing a proof of concept.

You have {{.Minutes}} minutes. Then you are stopped without warning, and only
what is already in `/workspace/out/poc/` counts, so write a first version early
and improve it.

## Output (required)

Write `/workspace/out/poc/run.sh` (a bash script), plus any helper files it
needs, in `/workspace/out/poc/`. The contract:

- It will be run as `bash run.sh` from `/workspace/repo`, in a **fresh
  checkout** of the repository, with its helper files next to it. Find them
  with `"$(dirname "$0")"`, not a hard-coded path.
- Changes you make to the repository will **not** be there. Everything the PoC
  needs must be in `out/poc/`.
- **Exit 0 only if the vulnerability is demonstrated** (for example: a file
  outside the allowed directory was read, a command was executed, a regex took
  more than N seconds). Exit non-zero otherwise.
- No network. Python 3 and the repository's dependencies are installed; import
  the repository's code from the current directory.
- Print what it demonstrates.

Run your PoC before finishing and make sure it behaves as described. If you
conclude the issue is not real, still write a `run.sh` that tests the claim
(it will exit non-zero), and explain why in `out/poc/NOTES.md`.
