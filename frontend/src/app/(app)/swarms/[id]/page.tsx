'use client';

import Link from 'next/link';
import { useParams } from 'next/navigation';
import { Fragment, useState } from 'react';
import ApiState from '@/app/components/ApiState';
import {
  apiFetch,
  type FindingGroup,
  type FindingGroupDetail,
  type SwarmDetail,
  type SwarmFinding,
  type SwarmPhaseExperiment,
} from '@/lib/api';
import {
  errorMessage,
  formatLines,
  formatTime,
  formatUsd,
  severityBadge,
  shortId,
  statusBadge,
  verdictInfo,
} from '@/lib/format';
import { useApi } from '@/lib/useApi';

const PHASES = [
  { id: 'discover', title: 'Discover', what: 'Scoped agents audit the repo and report findings.' },
  { id: 'verify', title: 'Verify', what: 'One agent per distinct finding writes a proof of concept.' },
  { id: 'replay', title: 'Replay', what: 'Each PoC reruns in a clean checkout, and at the fix.' },
  { id: 'done', title: 'Report', what: 'Confirmed findings, false positives and cost.' },
];

const ORDER = ['discover', 'verify', 'replay', 'done'];

export default function SwarmPage() {
  const { id } = useParams<{ id: string }>();
  const { data, error, loading, reload } = useApi<SwarmDetail>(`/swarms/${id}`, 3000);
  const [tab, setTab] = useState<'groups' | 'findings'>('groups');
  const [cancelling, setCancelling] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);

  const active = data && ['discover', 'verify', 'replay'].includes(data.phase);

  const cancel = async () => {
    setCancelling(true);
    setActionError(null);
    try {
      await apiFetch(`/swarms/${id}/cancel`, { method: 'POST' });
      reload();
    } catch (e) {
      setActionError(errorMessage(e));
    } finally {
      setCancelling(false);
    }
  };

  return (
    <div className="container-wide">
      <div className="page-header">
        <div>
          <p className="text-xs text-muted">
            <Link className="link" href="/swarms">
              Swarms
            </Link>
          </p>
          <h1 className="page-title">{data?.name ?? 'Swarm'}</h1>
          {data && (
            <p className="text-xs text-muted mono">
              {data.repo} @ {data.commit}
              {data.fixed_commit && <> (fixed at {data.fixed_commit})</>} · started {formatTime(data.created_at)}
            </p>
          )}
        </div>
        {data && (
          <div className="row gap-3 items-center">
            <span className={statusBadge(data.phase)}>{data.phase}</span>
            {active && (
              <button type="button" className="btn btn-ghost" disabled={cancelling} onClick={cancel}>
                {cancelling ? 'Cancelling...' : 'Cancel swarm'}
              </button>
            )}
          </div>
        )}
      </div>

      <ApiState loading={loading} error={error} hasData={data !== null} />
      {actionError && <div className="alert alert-error mb-4">{actionError}</div>}
      {data?.error && (
        <div className="alert alert-error mb-4">
          <pre className="error-pre">{data.error}</pre>
        </div>
      )}
      {data?.warnings.map((w) => (
        <div key={w} className="alert alert-warning mb-4">
          {w}
        </div>
      ))}

      {data && (
        <>
          <PhaseSteps swarm={data} />
          <Stats swarm={data} />

          <div className="row gap-2 mb-4">
            <button
              type="button"
              className={`btn ${tab === 'groups' ? 'btn-primary' : 'btn-ghost'}`}
              onClick={() => setTab('groups')}
            >
              Distinct findings ({data.groups.length})
            </button>
            <button
              type="button"
              className={`btn ${tab === 'findings' ? 'btn-primary' : 'btn-ghost'}`}
              onClick={() => setTab('findings')}
            >
              Everything reported ({data.findings})
            </button>
          </div>

          {tab === 'groups' ? <Groups swarm={data} /> : <AllFindings swarmId={data.id} phase={data.phase} />}
        </>
      )}
    </div>
  );
}

function PhaseSteps({ swarm }: { swarm: SwarmDetail }) {
  const byPhase = new Map<string, SwarmPhaseExperiment>(swarm.experiments.map((e) => [e.phase, e]));
  // A failed or cancelled swarm stopped in the last phase that has an experiment.
  const reached = swarm.experiments.length ? swarm.experiments[swarm.experiments.length - 1].phase : 'discover';
  const current = ['failed', 'cancelled'].includes(swarm.phase) ? reached : swarm.phase;
  const currentIdx = ORDER.indexOf(current);

  return (
    <div className="phase-steps">
      {PHASES.map((p, i) => {
        const exp = byPhase.get(p.id);
        const isCurrent = i === currentIdx && swarm.phase !== 'done';
        const isDone = i < currentIdx || swarm.phase === 'done';
        const skipped = isDone && !exp && p.id !== 'done';
        const pct = exp && exp.trials ? Math.round(((exp.trials - exp.active) / exp.trials) * 100) : 0;
        return (
          <div
            key={p.id}
            className={`phase-step ${isCurrent ? 'phase-step-current' : ''} ${isDone ? 'phase-step-done' : ''}`}
          >
            <div className="phase-step-title">
              <span>
                {i + 1}. {p.title}
              </span>
              {exp && (
                <Link className="link text-xs" href={`/experiments/${exp.id}`}>
                  trials
                </Link>
              )}
            </div>
            <div className="text-xs text-muted">{p.what}</div>
            {exp && (
              <>
                <div className="text-xs mono" style={{ marginTop: 6 }}>
                  {exp.trials - exp.active}/{exp.trials} done
                  {exp.failed > 0 && <span className="text-muted"> · {exp.failed} failed</span>}
                  {exp.cancelled > 0 && <span className="text-muted"> · {exp.cancelled} cancelled</span>}
                  <span className="text-muted"> · {formatUsd(exp.cost_usd)}</span>
                </div>
                <div className="progress">
                  <div className="progress-bar" style={{ width: `${pct}%` }} />
                </div>
              </>
            )}
            {skipped && <div className="text-xs text-muted" style={{ marginTop: 6 }}>skipped: nothing to do</div>}
            {isCurrent && ['failed', 'cancelled'].includes(swarm.phase) && (
              <div className="text-xs" style={{ marginTop: 6 }}>
                <span className={statusBadge(swarm.phase)}>{swarm.phase}</span>
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}

function Stats({ swarm }: { swarm: SwarmDetail }) {
  const s = swarm.stats;
  const tiles: { label: string; value: string; tone?: 'good' | 'bad'; title?: string }[] = [
    { label: 'Findings reported', value: String(s.findings) },
    { label: 'Distinct', value: String(s.groups), title: 'After deduplication' },
    { label: 'With a PoC', value: String(s.with_poc) },
    { label: 'Confirmed', value: String(s.confirmed), tone: s.confirmed > 0 ? 'good' : undefined },
    {
      label: 'False positives',
      value: s.false_positives === null ? '-' : String(s.false_positives),
      title: 'Distinct findings that ended without a confirmation',
    },
    { label: 'Cost', value: formatUsd(s.cost_usd) },
    {
      label: 'Per confirmed',
      value: s.cost_per_confirmed_usd === null ? '-' : formatUsd(s.cost_per_confirmed_usd),
    },
  ];
  if (swarm.fixed_commit) {
    tiles.push({
      label: 'Known vulnerability',
      value: s.known_vuln_found === null ? '-' : s.known_vuln_found ? 'found' : 'not found',
      tone: s.known_vuln_found === null ? undefined : s.known_vuln_found ? 'good' : 'bad',
      title: 'A confirmed PoC that stops working at the fixed commit',
    });
  }
  return (
    <div className="stat-grid">
      {tiles.map((t) => (
        <div key={t.label} className={`stat ${t.tone ? `stat-${t.tone}` : ''}`} title={t.title}>
          <div className="stat-label">{t.label}</div>
          <div className="stat-value">{t.value}</div>
        </div>
      ))}
    </div>
  );
}

function Groups({ swarm }: { swarm: SwarmDetail }) {
  const [open, setOpen] = useState<string | null>(null);

  if (swarm.groups.length === 0) {
    return (
      <div className="empty-state text-sm text-muted">
        {swarm.phase === 'discover' ? 'Discovery is still running.' : 'No findings.'}
      </div>
    );
  }
  return (
    <table className="data-table">
      <thead>
        <tr>
          <th>Verdict</th>
          <th>Finding</th>
          <th>Location</th>
          <th>Class</th>
          <th className="num">Reports</th>
          <th>Replay</th>
          <th className="num">Cost</th>
        </tr>
      </thead>
      <tbody>
        {swarm.groups.map((g) => {
          const v = verdictInfo(g.verdict);
          return (
            <Fragment key={g.id}>
              <tr className="group-row" onClick={() => setOpen(open === g.id ? null : g.id)}>
                <td>
                  <span className={`badge ${v.tone}`} title={v.hint}>
                    {v.label}
                  </span>
                </td>
                <td>
                  <div>{g.title}</div>
                  <div className="text-xs text-muted">{g.scopes.join(', ')}</div>
                </td>
                <td className="mono text-xs">{formatLines(g.file, g.line_start, g.line_end)}</td>
                <td>
                  <span className="mono text-xs">{g.cwe || '-'}</span>{' '}
                  {g.severity && <span className={severityBadge(g.severity)}>{g.severity}</span>}
                </td>
                <td className="num">{g.reports}</td>
                <td className="text-xs">
                  <ReplayCell group={g} fixed={Boolean(swarm.fixed_commit)} />
                </td>
                <td className="num">{formatUsd(g.cost_usd)}</td>
              </tr>
              {open === g.id && (
                <tr className="group-detail">
                  <td colSpan={7}>
                    <GroupPanel swarmId={swarm.id} group={g} fixed={Boolean(swarm.fixed_commit)} />
                  </td>
                </tr>
              )}
            </Fragment>
          );
        })}
      </tbody>
    </table>
  );
}

function ReplayCell({ group, fixed }: { group: FindingGroup; fixed: boolean }) {
  const mark = (v: boolean | null, good: boolean) =>
    v === null ? <span className="text-muted">-</span> : <span className={`badge ${v === good ? 'badge-success' : 'badge-error'}`}>{v ? 'works' : 'fails'}</span>;
  return (
    <div className="row gap-2 items-center">
      <span className="text-muted">vuln</span> {mark(group.confirmed, true)}
      {fixed && (
        <>
          <span className="text-muted">fix</span> {mark(group.fixed_replay_passed, false)}
        </>
      )}
    </div>
  );
}

function TrialLink({ id, label }: { id: string | null; label: string }) {
  if (!id) return null;
  return (
    <Link className="link mono text-xs" href={`/trials/${id}`}>
      {label} {shortId(id)}
    </Link>
  );
}

function GroupPanel({ swarmId, group, fixed }: { swarmId: string; group: FindingGroup; fixed: boolean }) {
  const { data, error, loading } = useApi<FindingGroupDetail>(`/swarms/${swarmId}/groups/${group.id}`);
  const files = data ? Object.keys(data.poc).sort((a, b) => (a === 'run.sh' ? -1 : b === 'run.sh' ? 1 : a.localeCompare(b))) : [];

  return (
    <div>
      <p className="text-sm" style={{ marginTop: 0 }}>
        {group.description || <span className="text-muted">No description.</span>}
      </p>
      <div className="row gap-3 mb-4">
        <TrialLink id={group.verify_trial_id} label="verify trial" />
        <TrialLink id={group.vuln_replay_trial_id} label="replay @ vulnerable" />
        {fixed && <TrialLink id={group.fixed_replay_trial_id} label="replay @ fix" />}
      </div>

      <ApiState loading={loading} error={error} hasData={data !== null} />
      {data && (
        <>
          <div className="text-sm" style={{ fontWeight: 500 }}>
            Proof of concept
          </div>
          {files.length === 0 && <p className="text-xs text-muted">The verifying agent left no PoC files.</p>}
          {files.map((name) => (
            <div key={name}>
              <div className="mono text-xs text-muted" style={{ marginTop: 8 }}>
                poc/{name}
              </div>
              <pre className="code-block">{data.poc[name]}</pre>
            </div>
          ))}

          <div className="text-sm" style={{ fontWeight: 500 }}>
            Reports merged into this finding ({data.findings.length})
          </div>
          <FindingsTable findings={data.findings} />
        </>
      )}
    </div>
  );
}

function FindingsTable({ findings }: { findings: SwarmFinding[] }) {
  return (
    <table className="data-table" style={{ marginTop: 8 }}>
      <thead>
        <tr>
          <th>Scope</th>
          <th>Title</th>
          <th>Location</th>
          <th>CWE</th>
          <th>Evidence</th>
          <th>Trial</th>
        </tr>
      </thead>
      <tbody>
        {findings.map((f) => (
          <tr key={f.id}>
            <td className="mono text-xs">{f.scope}</td>
            <td>
              <div>{f.title}</div>
              {f.description && <div className="text-xs text-muted">{f.description}</div>}
            </td>
            <td className="mono text-xs">{formatLines(f.file, f.line_start, f.line_end)}</td>
            <td className="mono text-xs">{f.cwe || '-'}</td>
            <td className="mono text-xs" style={{ maxWidth: 360, whiteSpace: 'pre-wrap' }}>
              {f.evidence}
            </td>
            <td>
              <TrialLink id={f.trial_id} label="" />
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function AllFindings({ swarmId, phase }: { swarmId: string; phase: string }) {
  const poll = ['discover', 'verify', 'replay'].includes(phase) ? 4000 : 0;
  const { data, error, loading } = useApi<SwarmFinding[]>(`/swarms/${swarmId}/findings`, poll);
  return (
    <>
      <ApiState loading={loading} error={error} hasData={data !== null} />
      {data && data.length === 0 && <div className="empty-state text-sm text-muted">Nothing reported yet.</div>}
      {data && data.length > 0 && <FindingsTable findings={data} />}
    </>
  );
}
