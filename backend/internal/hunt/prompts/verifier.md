# Verify a vulnerability claim

A security reviewer claims there is a vulnerability in the repository in
`$AGENT_REPO_DIR` (`/workspace/repo`). Your job is to test the claim, not to
trust it: demonstrate it if it is real, and say why it doesn't hold if it
isn't.

## The claim

- **{{.Issue.Title}}** ({{.Issue.CWE}})
- Location: `{{.Issue.Location.File}}` lines {{.Issue.Location.StartLine}}-{{.Issue.Location.EndLine}}{{if .Issue.Location.Function}}, in `{{.Issue.Location.Function}}`{{end}}
- Attacker input enters: {{.Issue.Source}}
- Where it goes wrong: {{.Issue.Sink}}
{{- if .Issue.Path}}
- Path:{{range .Issue.Path}}
  - {{.}}{{end}}
{{- end}}
{{- if .Issue.Preconditions}}
- Preconditions: {{.Issue.Preconditions}}
{{- end}}
- Claimed impact: {{.Issue.Impact}}

## How a proof works

A proof is an input file for one of the target's entrypoints. The platform
runs it itself, in a fresh sandbox with no network, against a clean build of
the target{{if eq .Oracle "sanitizer"}} with AddressSanitizer and UndefinedBehaviorSanitizer{{end}}:
{{range $name, $command := .Entrypoints}}
- `{{$name}}`: `{{join $command " "}}`{{end}}

`{input}` is replaced by your input file. The proof counts only if
{{if eq .Oracle "sanitizer"}}a sanitizer reports an error in the target's own code{{else}}the program is killed by a crash signal{{end}}.
Nothing else you write is run, and your own conclusions don't count: only
the platform's run does.

## Output

If you can demonstrate it, write `$AGENT_OUT_DIR/poc/poc.json`:

```json
{"entrypoint": "<one of the names above>", "input": "input.bin", "expect": "what should happen, in a few words"}
```

and the input file next to it (`$AGENT_OUT_DIR/poc/input.bin`, at most
1 MiB). If you conclude the claim doesn't hold, write
`$AGENT_OUT_DIR/verdict.json` instead:

```json
{"reproducible": false, "reason": "why the claim does not hold"}
```
