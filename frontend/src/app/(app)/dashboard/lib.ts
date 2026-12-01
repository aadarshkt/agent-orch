export interface Workflow {
  id: string;
  name: string;
  description: string;
  hitl_enabled: boolean;
  node_count: number;
  created_at: string;
}

/* One row of a run's event log. `at` is the server's timestamp, so a replayed
   run shows when each event happened, not when this page received it. `node`
   attributes the event to a step; `level` marks errors. */
export interface StreamEvent {
  id: number | null;
  event: string;
  data: string;
  node: string | null;
  level: string | null;
  at: number;
}

export function parseStreamEvent(raw: string): StreamEvent {
  const parsed = JSON.parse(raw) as Record<string, unknown>;
  const ts = typeof parsed.ts === 'string' ? Date.parse(parsed.ts) : NaN;
  const data =
    typeof parsed.data === 'string' ? parsed.data : JSON.stringify(parsed.data ?? '');
  return {
    id: typeof parsed.id === 'number' ? parsed.id : null,
    event: String(parsed.event ?? 'message'),
    data,
    node:
      typeof parsed.node === 'string' && parsed.node ? parsed.node : eventNodeId(data),
    level: typeof parsed.level === 'string' ? parsed.level : null,
    at: Number.isNaN(ts) ? Date.now() : ts,
  };
}

export function isErrorEvent(ev: StreamEvent) {
  return ev.level === 'error' || ev.event === 'error';
}

/* A file a node stored. Inputs and the full log live under `<node>--run`, so
   they never leak into a downstream node's context. */
export interface ArtifactItem {
  node_id: string;
  filename: string;
  size: number;
  url: string;
}

export const RUN_RECORD_SUFFIX = '--run';

export interface RunSummary {
  thread_id: string;
  workflow_id: string;
  status: string;
  current_step: string | null;
  error: string | null;
  created_at: string | null;
  updated_at: string | null;
  completed_at: string | null;
}

export interface NodeRepo {
  name: string;
  ref: string;
  repo: string;
  base_sha: string | null;
}

export interface NodeState {
  output: string | null;
  artifacts: string[];
  exit_code: number | null;
  commit: string | null;
  commit_url: string | null;
  pr_url: string | null;
  outputs: Record<string, unknown>;
  workspace: string | null;
  repos: NodeRepo[];
}

/* The high-level view of a run: one row per node, in declared graph order,
   derived by the backend from the checkpoint rather than replayed from the
   event stream — so it is still correct after a reload. */
export interface RunStep {
  id: string;
  index: number;
  status: 'pending' | 'running' | 'waiting' | 'completed' | 'failed' | 'skipped';
  exit_code: number | null;
  requires_approval: boolean;
  artifact_count: number;
  started_at?: string | null;
  finished_at?: string | null;
  duration_ms?: number | null;
  error?: string | null;
  traceback?: string | null;
}

/* The first step that failed and why. Later steps ran on its failure branch. */
export interface RunFailure {
  step: string;
  error: string;
}

export interface RunState {
  thread_id: string;
  workflow_id: string;
  status: string;
  current_step: string | null;
  error: string | null;
  created_at: string | null;
  completed_at: string | null;
  graph_status: string | null;
  approval_status: string | null;
  approval_reviewer: string | null;
  approval_comment: string | null;
  next: string[];
  inputs: Record<string, unknown>;
  pr_url: string | null;
  failure: RunFailure | null;
  steps: RunStep[];
  nodes: Record<string, NodeState>;
}

export type CopyFn = (value: string, key: string) => void;

/* ------------------------------------------------------------------ Status */

/* A status is an unknown string until the backend says otherwise, so every
   lookup falls back to a neutral tone rather than a wrong one. */
const BADGE_TONE: Record<string, string> = {
  completed: 'badge-success',
  failed: 'badge-error',
  paused: 'badge-warning',
  rejected: 'badge-error',
  running: 'badge-info',
};

const DOT_TONE: Record<string, string> = {
  completed: 'status-dot-success',
  failed: 'status-dot-danger',
  paused: 'status-dot-warning',
  rejected: 'status-dot-danger',
  running: 'status-dot-info',
};

export const STEP_TONE: Record<string, string> = {
  completed: 'status-dot-success',
  failed: 'status-dot-danger',
  running: 'status-dot-info status-dot-live',
  waiting: 'status-dot-warning',
  pending: 'status-dot-idle',
  skipped: 'status-dot-idle',
};

export function statusBadge(status: string) {
  return `badge ${BADGE_TONE[status] ?? 'badge-info'}`;
}

export function statusDot(status: string) {
  return `status-dot ${DOT_TONE[status] ?? 'status-dot-idle'}`;
}

export function formatTime(value: string | null) {
  return value ? new Date(value).toLocaleString() : '';
}

export function formatClock(ms: number) {
  return new Date(ms).toLocaleTimeString();
}

export function formatDuration(ms: number | null | undefined) {
  if (ms === null || ms === undefined) return '';
  if (ms < 1000) return `${ms}ms`;
  const s = ms / 1000;
  if (s < 60) return `${s.toFixed(1)}s`;
  return `${Math.floor(s / 60)}m ${Math.round(s % 60)}s`;
}

export function formatBytes(n: number) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}

export function errorMessage(e: unknown) {
  return e instanceof Error ? e.message : String(e);
}

/* Pulls the node identifier out of an event payload for its own column. The
   payload itself is still rendered in full, so this only adds an index to it. */
export function eventNodeId(data: string): string | null {
  try {
    const parsed: unknown = JSON.parse(data);
    if (parsed && typeof parsed === 'object') {
      const record = parsed as Record<string, unknown>;
      for (const key of ['node', 'node_id', 'agent', 'step']) {
        const value = record[key];
        if (typeof value === 'string' && value) return value;
      }
    }
  } catch {
    /* Not JSON — the payload column carries it on its own. */
  }
  return null;
}

export function shortId(id: string) {
  return id.slice(0, 8);
}

/* The run's steps in graph order. A checkpoint without a step list still has
   its nodes, so those stand in — each node's dot reports what actually
   happened: exit 0 succeeded, non-zero failed, no code means it never finished. */
export function runSteps(run: RunState): RunStep[] {
  if (run.steps.length > 0) return run.steps;
  return Object.entries(run.nodes).map(([id, node], index) => {
    const exit = node.exit_code ?? null;
    return {
      id,
      index,
      status: exit === null ? 'pending' : exit === 0 ? 'completed' : 'failed',
      exit_code: exit,
      requires_approval: false,
      artifact_count: node.artifacts?.length ?? 0,
    };
  });
}
