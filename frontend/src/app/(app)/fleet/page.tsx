'use client';

import ApiState from '@/app/components/ApiState';
import type { Fleet } from '@/lib/api';
import { formatTime, statusDot } from '@/lib/format';
import { useApi } from '@/lib/useApi';

export default function FleetPage() {
  const { data, error, loading } = useApi<Fleet>('/fleet', 5000);
  const capacity = data?.runners.reduce((n, r) => n + r.capacity, 0) ?? 0;
  const running = data?.runners.reduce((n, r) => n + r.running, 0) ?? 0;

  return (
    <div className="container">
      <div className="page-header">
        <div>
          <h1 className="page-title">Fleet</h1>
          {data && (
            <p className="text-sm text-muted">
              {running} of {capacity} sandbox slots busy. Your trials: {data.counts.running + data.counts.leased}{' '}
              running, {data.counts.queued} queued.
            </p>
          )}
        </div>
      </div>

      <ApiState loading={loading} error={error} hasData={data !== null} />

      {data && data.runners.length === 0 && (
        <div className="empty-state text-sm text-muted">
          No runners. Start one with <span className="mono">python -m src.runner</span>.
        </div>
      )}

      {data && data.runners.length > 0 && (
        <table className="data-table">
          <thead>
            <tr>
              <th>Runner</th>
              <th>Host</th>
              <th className="num">Busy</th>
              <th>Last heartbeat</th>
              <th>Version</th>
            </tr>
          </thead>
          <tbody>
            {data.runners.map((r) => (
              <tr key={r.id}>
                <td>
                  <span className={statusDot(r.healthy ? 'succeeded' : 'failed')} /> <span className="mono">{r.id}</span>
                </td>
                <td>{r.host}</td>
                <td className="num">
                  {r.running}/{r.capacity}
                </td>
                <td className="text-muted">{formatTime(r.last_heartbeat_at)}</td>
                <td className="mono text-xs">{r.version}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
