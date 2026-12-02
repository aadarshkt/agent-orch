'use client';

import Link from 'next/link';
import { useParams } from 'next/navigation';
import { useMemo } from 'react';
import ApiState from '@/app/components/ApiState';
import type { ExperimentDetail, MatrixCell } from '@/lib/api';
import { formatUsd, statusBadge } from '@/lib/format';
import { useApi } from '@/lib/useApi';

/* Results matrix: one row per task, one column per agent/model variant. Each
   cell is the pass count over that cell's gradable trials; infra failures are
   shown apart because they say nothing about the model. */
export default function ExperimentPage() {
  const { id } = useParams<{ id: string }>();
  const { data, error, loading } = useApi<ExperimentDetail>(`/experiments/${id}`, 5000);

  const { tasks, variants, cells } = useMemo(() => {
    const matrix = data?.matrix ?? [];
    const variantKey = (c: MatrixCell) => `${c.agent} / ${c.model}`;
    return {
      tasks: [...new Set(matrix.map((c) => c.task))],
      variants: [...new Set(matrix.map(variantKey))],
      cells: new Map(matrix.map((c) => [`${c.task}::${variantKey(c)}`, c])),
    };
  }, [data]);

  return (
    <div className="container-wide">
      <div className="page-header">
        <div>
          <p className="text-xs text-muted">
            <Link className="link" href="/experiments">
              Experiments
            </Link>
          </p>
          <h1 className="page-title">{data?.name ?? 'Experiment'}</h1>
        </div>
        {data && (
          <div className="row gap-3 items-center">
            <span className={statusBadge(data.status)}>{data.status}</span>
            <span className="text-sm text-muted">{formatUsd(data.cost_usd)}</span>
          </div>
        )}
      </div>

      <ApiState loading={loading} error={error} hasData={data !== null} />

      {data && tasks.length === 0 && (
        <div className="empty-state text-sm text-muted">No results yet.</div>
      )}

      {data && tasks.length > 0 && (
        <div className="matrix-scroll">
          <table className="data-table matrix">
            <thead>
              <tr>
                <th>Task</th>
                {variants.map((v) => (
                  <th key={v}>{v}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {tasks.map((task) => (
                <tr key={task}>
                  <td className="mono">{task}</td>
                  {variants.map((v) => {
                    const c = cells.get(`${task}::${v}`);
                    if (!c) return <td key={v} className="text-muted">-</td>;
                    const gradable = c.trials - c.infra_failed;
                    const tone =
                      gradable === 0 ? 'cell-none' : c.passed === gradable ? 'cell-pass' : c.passed === 0 ? 'cell-fail' : 'cell-mixed';
                    return (
                      <td key={v} className={`matrix-cell ${tone}`}>
                        <Link className="link" href={`/trials/${c.trial_ids[0]}`}>
                          {c.passed}/{gradable}
                        </Link>
                        {c.infra_failed > 0 && (
                          <span className="text-xs text-muted"> +{c.infra_failed} infra</span>
                        )}
                      </td>
                    );
                  })}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
