'use client';

import Link from 'next/link';
import { useParams } from 'next/navigation';
import ApiState from '@/app/components/ApiState';
import TrialLog from '@/app/components/run/TrialLog';
import type { Grade, LlmCall, Trial } from '@/lib/api';
import { formatDuration, formatTime, formatUsd, statusBadge } from '@/lib/format';
import { useApi } from '@/lib/useApi';

/* One trial: what it was, how it ended, its live log, and its trajectory as
   the model saw it (every call the gateway proxied, in order). */
export default function TrialPage() {
  const { id } = useParams<{ id: string }>();
  const trial = useApi<Trial>(`/trials/${id}`, 3000);
  const calls = useApi<LlmCall[]>(`/trials/${id}/llm-calls`, 3000);
  const grades = useApi<Grade[]>(`/trials/${id}/grades`);
  const t = trial.data;

  return (
    <div className="container-wide">
      <div className="page-header">
        <div>
          {t && (
            <p className="text-xs text-muted">
              <Link className="link" href={`/experiments/${t.experiment_id}`}>
                Experiment
              </Link>
            </p>
          )}
          <h1 className="page-title">
            {t ? `${t.agent_name} / ${t.model} / seed ${t.seed}` : 'Trial'}
          </h1>
        </div>
        {t && <span className={statusBadge(t.status)}>{t.status}</span>}
      </div>

      <ApiState loading={trial.loading} error={trial.error} hasData={t !== null} />

      {t && (
        <div className="kv-table mb-6">
          <Row label="Failure">{t.failure_kind ? `${t.failure_kind}: ${t.error ?? ''}` : '-'}</Row>
          <Row label="Exit code">{t.exit_code ?? '-'}</Row>
          <Row label="Attempts">{t.attempts}</Row>
          <Row label="Started">{formatTime(t.started_at) || '-'}</Row>
          <Row label="Finished">{formatTime(t.finished_at) || '-'}</Row>
          <Row label="Tokens">
            {t.input_tokens.toLocaleString()} in / {t.output_tokens.toLocaleString()} out
          </Row>
          <Row label="Cost">{formatUsd(t.cost_usd)}</Row>
        </div>
      )}

      <h2 className="heading mb-4">Grades</h2>
      <ApiState loading={grades.loading} error={grades.error} hasData={grades.data !== null} />
      {grades.data && grades.data.length === 0 && <p className="text-sm text-muted mb-6">Not graded yet.</p>}
      {grades.data && grades.data.length > 0 && (
        <table className="data-table mb-6">
          <tbody>
            {grades.data.map((g) => (
              <tr key={g.grader}>
                <td>{g.grader}</td>
                <td>
                  <span className={statusBadge(g.passed === null ? 'cancelled' : g.passed ? 'succeeded' : 'failed')}>
                    {g.passed === null ? 'ungradable' : g.passed ? 'passed' : 'failed'}
                  </span>
                </td>
                <td className="mono text-xs">{String(g.details.output ?? g.details.reason ?? '')}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}

      <h2 className="heading mb-4">Log</h2>
      <div className="mb-6">
        <TrialLog key={id} trialId={id} />
      </div>

      <h2 className="heading mb-4">Trajectory</h2>
      <ApiState loading={calls.loading} error={calls.error} hasData={calls.data !== null} />
      {calls.data && calls.data.length === 0 && <p className="text-sm text-muted">No model calls recorded.</p>}
      {calls.data && calls.data.length > 0 && (
        <table className="data-table">
          <thead>
            <tr>
              <th className="num">#</th>
              <th>Model</th>
              <th>Tools called</th>
              <th>Stop</th>
              <th className="num">Tokens in/out</th>
              <th className="num">Latency</th>
              <th className="num">Cost</th>
            </tr>
          </thead>
          <tbody>
            {calls.data.map((c) => (
              <tr key={c.seq} className={c.error || c.status_code >= 400 ? 'row-error' : ''}>
                <td className="num">{c.seq}</td>
                <td className="mono text-xs">{c.model}</td>
                <td className="mono text-xs">{c.tool_calls.map((tc) => tc.name).join(', ') || '-'}</td>
                <td className="text-xs">{c.error ?? c.stop_reason ?? ''}</td>
                <td className="num">
                  {c.input_tokens}/{c.output_tokens}
                </td>
                <td className="num">{formatDuration(c.duration_ms)}</td>
                <td className="num">{formatUsd(c.cost_usd)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}

function Row({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="kv-row">
      <span className="kv-key">{label}</span>
      <span className="kv-value">{children}</span>
    </div>
  );
}
