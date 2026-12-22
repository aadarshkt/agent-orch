'use client';

import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { useState } from 'react';
import { ApiError, apiFetch, type SwarmDetail } from '@/lib/api';
import { errorMessage } from '@/lib/format';

/* A swarm is one YAML file (backend/internal/config/swarm.go). The editor
   starts from a preset; the API validates the text and answers with every
   problem it found. */

const PRESETS = [
  {
    id: 'toy-fake',
    title: 'Toy repo, fake agent',
    blurb: 'The whole pipeline for $0, using a model-free pattern-matching agent. Needs make-repo.sh and the swarm-fake image.',
    yaml: `version: 1
kind: swarm
name: toy-fake
description: Fake agent against the toy repo.

target:
  repo: /tmp/agent-orch-toy-repo   # backend/examples/swarm/toy/make-repo.sh
  commit: vulnerable
  fixed_commit: fixed

runtime:
  name: swarm-fake
  image: agent-orch-swarm-fake:latest

model: none
scopes: [path-traversal, injection]
replicas: 2

limits:
  timeout: 5m
  max_concurrency: 10

sandbox:
  network: none
`,
  },
  {
    id: 'toy-claude',
    title: 'Toy repo, Claude Code',
    blurb: 'A real agent through the gateway. Needs the claude-code image and an ANTHROPIC_API_KEY tenant secret.',
    yaml: `version: 1
kind: swarm
name: toy-claude
description: Claude Code against the toy repo.

target:
  repo: /tmp/agent-orch-toy-repo
  commit: vulnerable
  fixed_commit: fixed

runtime:
  name: claude-code
  image: agent-orch-claude-code:latest
  env:
    CLAUDE_MAX_TURNS: "40"

model: claude-sonnet-5-5
scopes: [path-traversal, injection]
replicas: 2

budget:
  per_trial_usd: 1.00
verify:
  per_trial_usd: 1.00
  timeout: 15m

limits:
  timeout: 15m
  max_concurrency: 4

sandbox:
  network: gateway-only
`,
  },
  {
    id: 'toy-opencode',
    title: 'Toy repo, opencode (free)',
    blurb: 'opencode on a free OpenCode Zen model: no account, no key. Needs the opencode image; the gateway must reach opencode.ai.',
    yaml: `version: 1
kind: swarm
name: toy-opencode
description: opencode (free Zen model) against the toy repo.

target:
  repo: /tmp/agent-orch-toy-repo
  commit: vulnerable
  fixed_commit: fixed

runtime:
  name: opencode
  image: agent-orch-opencode:latest

# Free: opencode/big-pickle, opencode/<id>-free. With an OPENROUTER_API_KEY
# tenant secret: openrouter/<vendor>/<id>:free.
model: opencode/big-pickle
scopes: [path-traversal, injection]
replicas: 2

verify:
  timeout: 15m

limits:
  timeout: 15m
  max_concurrency: 4

sandbox:
  network: gateway-only
`,
  },
  {
    id: 'toy-commandcode',
    title: 'Toy repo, Command Code (free)',
    blurb: 'Command Code on a free model. Needs the commandcode image and a COMMAND_CODE_API_KEY tenant secret (the account needs $1 of credits, though the model is free).',
    yaml: `version: 1
kind: swarm
name: toy-commandcode
description: Command Code (free model) against the toy repo.

target:
  repo: /tmp/agent-orch-toy-repo
  commit: vulnerable
  fixed_commit: fixed

runtime:
  name: commandcode
  image: agent-orch-commandcode:latest
  env:
    CMD_MAX_TURNS: "40"

# DeepSeek V4.1 Flash: about $0.30 a run off-peak, double in its peak hours
# (Mon-Fri 01-04 and 06-10 UTC; set OFF_PEAK_ONLY=true for the runner to wait
# them out). Free models end in :free, e.g. beam-contributor:free.
model: deepseek/deepseek-v4.1-flash
scopes: [path-traversal, injection]
replicas: 2

verify:
  timeout: 15m

limits:
  timeout: 15m
  max_concurrency: 4

sandbox:
  network: gateway-only
`,
  },
  {
    id: 'blank',
    title: 'Your own repository',
    blurb: 'A template: a repo at the commit before a known fix, so the report can say whether the swarm found it.',
    yaml: `version: 1
kind: swarm
name: my-audit

target:
  repo: https://github.com/OWNER/REPO
  commit: VULNERABLE_SHA        # what the agents audit
  fixed_commit: FIXED_SHA       # optional: the known fix

runtime:
  name: claude-code
  image: agent-orch-claude-code:latest   # extend it with the repo's dependencies

model: claude-sonnet-5-5
# Built-in scopes: path-traversal, injection, deserialization, ssrf, authz, redos.
# Or {id: parser, focus: "the tokenizer in src/lex.py"}.
scopes: [path-traversal, injection, deserialization, ssrf, authz, redos]
replicas: 3

instructions: |
  Optional notes for every discovery agent, e.g. where the public API is.

budget:
  per_trial_usd: 2.00
verify:
  per_trial_usd: 1.00

limits:
  timeout: 30m
  max_concurrency: 10

sandbox:
  network: gateway-only
`,
  },
];

export default function NewSwarmPage() {
  const router = useRouter();
  const [preset, setPreset] = useState(PRESETS[0].id);
  const [yaml, setYaml] = useState(PRESETS[0].yaml);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async () => {
    setSubmitting(true);
    setError(null);
    try {
      const created = await apiFetch<SwarmDetail>('/swarms', { method: 'POST', body: JSON.stringify({ yaml }) });
      router.push(`/swarms/${created.id}`);
    } catch (e) {
      setError(e instanceof ApiError && e.status === 401 ? 'No valid API key: add one in Settings.' : errorMessage(e));
      setSubmitting(false);
    }
  };

  return (
    <div className="container">
      <div className="page-header">
        <div>
          <p className="text-xs text-muted">
            <Link className="link" href="/swarms">
              Swarms
            </Link>
          </p>
          <h1 className="page-title">New swarm</h1>
        </div>
      </div>

      <div className="preset-row">
        {PRESETS.map((p) => (
          <button
            key={p.id}
            type="button"
            className={`preset ${preset === p.id ? 'preset-active' : ''}`}
            onClick={() => {
              setPreset(p.id);
              setYaml(p.yaml);
              setError(null);
            }}
          >
            <div className="text-sm">{p.title}</div>
            <div className="text-xs text-muted">{p.blurb}</div>
          </button>
        ))}
      </div>

      <div className="form-field">
        <label className="form-label" htmlFor="swarm-yaml">
          swarm.yaml
        </label>
        <p className="form-description">
          Discovery runs every scope <span className="mono">replicas</span> times. Then each distinct finding gets a
          verification run that writes a PoC, and each PoC is replayed in a clean checkout and at the fixed commit.
        </p>
        <textarea
          id="swarm-yaml"
          className="form-input yaml-editor"
          spellCheck={false}
          value={yaml}
          onChange={(e) => setYaml(e.target.value)}
        />
      </div>

      {error && (
        <div className="alert alert-error mb-4">
          <pre className="error-pre">{error}</pre>
        </div>
      )}

      <div className="row gap-2">
        <button type="button" className="btn btn-primary" disabled={submitting || !yaml.trim()} onClick={submit}>
          {submitting ? 'Starting...' : 'Start swarm'}
        </button>
        <Link className="btn btn-ghost" href="/swarms">
          Cancel
        </Link>
      </div>
    </div>
  );
}
