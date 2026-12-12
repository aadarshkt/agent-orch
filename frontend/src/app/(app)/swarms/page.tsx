'use client';

import Link from 'next/link';
import ApiState from '@/app/components/ApiState';
import type { SwarmSummary } from '@/lib/api';
import { formatTime, formatUsd, statusBadge } from '@/lib/format';
import { useApi } from '@/lib/useApi';

/* Security swarms: many agents auditing one repository at one commit. */
export default function SwarmsPage() {
  const { data, error, loading } = useApi<SwarmSummary[]>('/swarms', 4000);

  return (
    <div className="container">
      <div className="page-header">
        <div>
          <h1 className="page-title">Swarms</h1>
          <p className="text-sm text-muted">
            Many agents audit one repository, findings are deduplicated, and every one is verified with a
            proof of concept.
          </p>
        </div>
        <Link className="btn btn-primary" href="/swarms/new">
          New swarm
        </Link>
      </div>

      <ApiState loading={loading} error={error} hasData={data !== null} />

      {data && data.length === 0 && (
        <div className="empty-state">
          <h3>No swarms yet</h3>
          <p className="text-sm">
            <Link className="link" href="/swarms/new">
              Start one
            </Link>{' '}
            from a preset, or run <span className="mono">orch swarm run swarm.yaml</span>.
          </p>
        </div>
      )}

      {data && data.length > 0 && (
        <table className="data-table">
          <thead>
            <tr>
              <th>Name</th>
              <th>Phase</th>
              <th>Target</th>
              <th className="num">Findings</th>
              <th className="num">Distinct</th>
              <th className="num">Confirmed</th>
              <th className="num">Cost</th>
              <th>Created</th>
            </tr>
          </thead>
          <tbody>
            {data.map((s) => (
              <tr key={s.id}>
                <td>
                  <Link className="link" href={`/swarms/${s.id}`}>
                    {s.name}
                  </Link>
                </td>
                <td>
                  <span className={statusBadge(s.phase)} title={s.error ?? undefined}>
                    {s.phase}
                  </span>
                </td>
                <td className="mono text-xs">
                  {s.repo.replace(/^https?:\/\//, '')} @ {s.commit}
                </td>
                <td className="num">{s.findings}</td>
                <td className="num">{s.group_count}</td>
                <td className="num">{s.confirmed}</td>
                <td className="num">{formatUsd(s.cost_usd)}</td>
                <td className="text-muted">{formatTime(s.created_at)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
