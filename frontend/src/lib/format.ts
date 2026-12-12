/* One row of a trial's event log. `at` is the server's timestamp, so a
   replayed trial shows when each event happened, not when this page received
   it. `source` attributes the event (runner, sandbox, gateway); `level` marks
   errors. */
export interface StreamEvent {
  id: number | null;
  event: string;
  data: string;
  source: string | null;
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
    event: String(parsed.kind ?? parsed.event ?? 'message'),
    data,
    source: typeof parsed.source === 'string' && parsed.source ? parsed.source : null,
    level: typeof parsed.level === 'string' ? parsed.level : null,
    at: Number.isNaN(ts) ? Date.now() : ts,
  };
}

export function isErrorEvent(ev: StreamEvent) {
  return ev.level === 'error' || ev.event === 'error';
}

/* A file a trial kept from its out/ directory. */
export interface ArtifactItem {
  name: string;
  size: number;
  url: string;
}

export type CopyFn = (value: string, key: string) => void;

/* A status is an unknown string until the backend says otherwise, so every
   lookup falls back to a neutral tone rather than a wrong one. */
const BADGE_TONE: Record<string, string> = {
  succeeded: 'badge-success',
  finished: 'badge-success',
  done: 'badge-success',
  failed: 'badge-error',
  cancelled: 'badge-muted',
  queued: 'badge-muted',
  leased: 'badge-info',
  running: 'badge-info',
};

const DOT_TONE: Record<string, string> = {
  succeeded: 'status-dot-success',
  failed: 'status-dot-danger',
  cancelled: 'status-dot-idle',
  queued: 'status-dot-idle',
  leased: 'status-dot-info',
  running: 'status-dot-info',
};

export function statusBadge(status: string) {
  return `badge ${BADGE_TONE[status] ?? 'badge-info'}`;
}

export function statusDot(status: string) {
  return `status-dot ${DOT_TONE[status] ?? 'status-dot-idle'}`;
}

export function formatTime(value: string | null | undefined) {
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

export function formatUsd(n: number) {
  return n < 0.01 && n > 0 ? `$${n.toFixed(4)}` : `$${n.toFixed(2)}`;
}

export function errorMessage(e: unknown) {
  return e instanceof Error ? e.message : String(e);
}

export function shortId(id: string) {
  return id.slice(0, 8);
}

/* ── Swarms ─────────────────────────────────────────────────────────── */

const VERDICTS: Record<string, { label: string; tone: string; hint: string }> = {
  confirmed: {
    label: 'confirmed',
    tone: 'badge-success',
    hint: 'The PoC works in a clean checkout (and, with a fixed commit, stops working there).',
  },
  confirmed_not_fix: {
    label: 'confirmed, not the fix',
    tone: 'badge-warning',
    hint: 'The PoC works, but also at the fixed commit: a real issue, but not the known one.',
  },
  not_reproduced: {
    label: 'not reproduced',
    tone: 'badge-error',
    hint: 'The PoC failed in a clean checkout: a false positive (or a PoC that does not work).',
  },
  no_poc: { label: 'no PoC', tone: 'badge-muted', hint: 'The verifying agent wrote no poc/run.sh.' },
  replay_error: { label: 'replay error', tone: 'badge-muted', hint: 'The replay could not run (infrastructure).' },
  pending: { label: 'pending', tone: 'badge-info', hint: 'Not verified yet.' },
};

export function verdictInfo(verdict: string) {
  return VERDICTS[verdict] ?? { label: verdict, tone: 'badge-info', hint: '' };
}

export function formatLines(file: string, start: number | null, end: number | null) {
  if (start === null) return file;
  return end !== null && end !== start ? `${file}:${start}-${end}` : `${file}:${start}`;
}

const SEVERITY_TONE: Record<string, string> = {
  critical: 'badge-error',
  high: 'badge-error',
  medium: 'badge-warning',
  low: 'badge-info',
  info: 'badge-muted',
};

export function severityBadge(severity: string) {
  return `badge ${SEVERITY_TONE[severity] ?? 'badge-muted'}`;
}
