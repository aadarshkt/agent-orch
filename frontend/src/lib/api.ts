/* Typed client for the backend API. The shapes mirror backend/internal/api/schemas.go. */

export const API_BASE = process.env.NEXT_PUBLIC_API_BASE || 'http://localhost:8010';

const KEY_STORAGE = 'agent-orch.api-key';

export function getApiKey(): string | null {
  try {
    return window.localStorage.getItem(KEY_STORAGE);
  } catch {
    return null;
  }
}

const keyListeners = new Set<() => void>();

export function setApiKey(key: string | null) {
  try {
    if (key) window.localStorage.setItem(KEY_STORAGE, key);
    else window.localStorage.removeItem(KEY_STORAGE);
  } catch {
    /* Storage blocked: nothing persists. */
  }
  keyListeners.forEach((notify) => notify());
}

/* For useSyncExternalStore: re-render when the key changes here or in another tab. */
export function subscribeApiKey(notify: () => void) {
  keyListeners.add(notify);
  window.addEventListener('storage', notify);
  return () => {
    keyListeners.delete(notify);
    window.removeEventListener('storage', notify);
  };
}

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string
  ) {
    super(message);
  }

  /* 501 means the backend route is scaffolded but not built yet. */
  get notBuilt() {
    return this.status === 501;
  }
}

export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const key = getApiKey();
  const headers = new Headers(init.headers);
  if (key) headers.set('Authorization', `Bearer ${key}`);
  if (init.body && !headers.has('Content-Type')) headers.set('Content-Type', 'application/json');
  const res = await fetch(`${API_BASE}${path}`, { ...init, headers });
  if (!res.ok) {
    let detail = `HTTP ${res.status}`;
    try {
      const body = (await res.json()) as { detail?: unknown };
      if (body.detail) detail = typeof body.detail === 'string' ? body.detail : JSON.stringify(body.detail);
    } catch {
      /* Not JSON: keep the status line. */
    }
    throw new ApiError(res.status, detail);
  }
  return (await res.json()) as T;
}

export interface StatusCounts {
  queued: number;
  leased: number;
  running: number;
  succeeded: number;
  failed: number;
  cancelled: number;
}

export interface Experiment {
  id: string;
  name: string;
  status: string;
  created_at: string;
  finished_at: string | null;
  counts: StatusCounts;
  cost_usd: number;
}

export interface MatrixCell {
  task: string;
  agent: string;
  model: string;
  trials: number;
  passed: number;
  infra_failed: number;
  mean_cost_usd: number;
  trial_ids: string[];
}

export interface ExperimentDetail extends Experiment {
  spec: Record<string, unknown>;
  matrix: MatrixCell[];
}

export interface Trial {
  id: string;
  experiment_id: string;
  agent_name: string;
  model: string;
  seed: number;
  status: string;
  failure_kind: string | null;
  error: string | null;
  exit_code: number | null;
  attempts: number;
  queued_at: string;
  started_at: string | null;
  finished_at: string | null;
  cost_usd: number;
  input_tokens: number;
  output_tokens: number;
  llm_calls: number;
  score: number | null;
}

export interface LlmCall {
  seq: number;
  provider: string;
  model: string;
  started_at: string;
  duration_ms: number;
  status_code: number;
  input_tokens: number;
  output_tokens: number;
  cost_usd: number;
  stop_reason: string | null;
  tool_calls: { name: string; args_preview?: string }[];
  error: string | null;
}

export interface Grade {
  grader: string;
  passed: boolean | null;
  score: number | null;
  details: Record<string, unknown>;
}

export interface RunnerInfo {
  id: string;
  host: string;
  version: string;
  capacity: number;
  running: number;
  last_heartbeat_at: string;
  healthy: boolean;
}

export interface Fleet {
  runners: RunnerInfo[];
  counts: StatusCounts;
}

/* ── Swarms (backend/internal/swarm/report.go) ───────────────────────── */

export type SwarmPhase = 'discover' | 'verify' | 'replay' | 'done' | 'failed' | 'cancelled';

export type Verdict =
  | 'pending'
  | 'no_poc'
  | 'replay_error'
  | 'not_reproduced'
  | 'confirmed'
  | 'confirmed_not_fix';

export interface SwarmSummary {
  id: string;
  name: string;
  phase: SwarmPhase;
  error: string | null;
  repo: string;
  commit: string;
  fixed_commit: string;
  created_at: string;
  finished_at: string | null;
  findings: number;
  group_count: number;
  confirmed: number;
  cost_usd: number;
}

export interface SwarmPhaseExperiment {
  phase: string;
  id: string;
  status: string;
  trials: number;
  active: number;
  succeeded: number;
  failed: number;
  cancelled: number;
  cost_usd: number;
}

export interface SwarmStats {
  findings: number;
  groups: number;
  with_poc: number;
  confirmed: number;
  false_positives: number | null;
  known_vuln_found: boolean | null;
  cost_usd: number;
  cost_per_confirmed_usd: number | null;
}

export interface FindingGroup {
  id: string;
  title: string;
  cwe: string;
  severity: string;
  file: string;
  line_start: number | null;
  line_end: number | null;
  description: string;
  reports: number;
  scopes: string[];
  poc_files: string[];
  verify_trial_id: string | null;
  vuln_replay_trial_id: string | null;
  fixed_replay_trial_id: string | null;
  confirmed: boolean | null;
  fixed_replay_passed: boolean | null;
  verdict: Verdict;
  cost_usd: number;
}

export interface SwarmDetail extends SwarmSummary {
  spec: Record<string, unknown>;
  experiments: SwarmPhaseExperiment[];
  stats: SwarmStats;
  groups: FindingGroup[];
  warnings: string[];
}

export interface SwarmFinding {
  id: string;
  trial_id: string;
  group_id: string | null;
  scope: string;
  title: string;
  cwe: string;
  severity: string;
  file: string;
  line_start: number | null;
  line_end: number | null;
  description: string;
  evidence: string;
  poc_hint: string;
}

export interface FindingGroupDetail {
  group: FindingGroup;
  poc: Record<string, string>;
  findings: SwarmFinding[];
}
