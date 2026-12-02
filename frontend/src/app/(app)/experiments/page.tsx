'use client';

import Link from 'next/link';
import ApiState from '@/app/components/ApiState';
import type { Experiment } from '@/lib/api';
import { formatTime, formatUsd, statusBadge } from '@/lib/format';
import { useApi } from '@/lib/useApi';

export default function ExperimentsPage() {
  const { data, error, loading } = useApi<Experiment[]>('/experiments', 5000);

  return (
    <div className="container">
      <div className="page-header">
        <div>
          <h1 className="page-title">Experiments</h1>
          <p className="text-sm text-muted">
            Submit with <span className="mono">orch run experiment.yaml</span>.
          </p>
        </div>
      </div>

      <ApiState loading={loading} error={error} hasData={data !== null} />

      {data && data.length === 0 && (
        <div className="empty-state text-sm text-muted">No experiments yet.</div>
      )}

      {data && data.length > 0 && (
        <table className="data-table">
          <thead>
            <tr>
              <th>Name</th>
              <th>Status</th>
              <th className="num">Running</th>
              <th className="num">Succeeded</th>
              <th className="num">Failed</th>
              <th className="num">Queued</th>
              <th className="num">Cost</th>
              <th>Created</th>
            </tr>
          </thead>
          <tbody>
            {data.map((e) => (
              <tr key={e.id}>
                <td>
                  <Link className="link" href={`/experiments/${e.id}`}>
                    {e.name}
                  </Link>
                </td>
                <td>
                  <span className={statusBadge(e.status)}>{e.status}</span>
                </td>
                <td className="num">{e.counts.running + e.counts.leased}</td>
                <td className="num">{e.counts.succeeded}</td>
                <td className="num">{e.counts.failed}</td>
                <td className="num">{e.counts.queued}</td>
                <td className="num">{formatUsd(e.cost_usd)}</td>
                <td className="text-muted">{formatTime(e.created_at)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
