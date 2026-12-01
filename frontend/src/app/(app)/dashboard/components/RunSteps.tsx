import { useState } from 'react';
import {
  RUN_RECORD_SUFFIX,
  STEP_TONE,
  formatBytes,
  formatClock,
  formatDuration,
  isErrorEvent,
  runSteps,
  type ArtifactItem,
  type CopyFn,
  type NodeState,
  type RunState,
  type RunStep,
  type StreamEvent,
} from '../lib';
import ArtifactViewer from './ArtifactViewer';

/* The run as a sequence of steps. Each step opens into everything needed to
   debug it: the error, its own log lines, what it was given, and what it
   produced. A failed step opens by default — it is the one to read. */
export default function RunSteps({
  run,
  events,
  artifacts,
  focusStep,
  copiedKey,
  onCopy,
}: {
  run: RunState;
  events: StreamEvent[];
  artifacts: ArtifactItem[];
  focusStep: string | null;
  copiedKey: string | null;
  onCopy: CopyFn;
}) {
  const steps = runSteps(run);
  const done = steps.filter((s) => s.status === 'completed').length;

  return (
    <div className="run-progress">
      {run.error && !run.failure && <div className="alert alert-error">{run.error}</div>}

      <div className="run-progress-head">
        <span className="run-progress-title">
          {done} of {steps.length} steps complete
        </span>
        {steps.some((s) => s.status === 'running') && (
          <span className="text-xs text-muted">running {run.current_step}</span>
        )}
        {steps.some((s) => s.status === 'waiting') && (
          <span className="text-xs text-muted">waiting at {run.current_step}</span>
        )}
      </div>

      {steps.length === 0 ? (
        <p className="text-muted text-sm">No steps recorded for this run.</p>
      ) : (
        <ol className="run-steps">
          {steps.map((step) => (
            <StepRow
              key={step.id}
              step={step}
              detail={run.nodes[step.id]}
              events={events.filter((ev) => ev.node === step.id)}
              outputs={artifacts.filter((a) => a.node_id === step.id)}
              record={artifacts.filter((a) => a.node_id === step.id + RUN_RECORD_SUFFIX)}
              open={step.status === 'failed' || focusStep === step.id}
              copiedKey={copiedKey}
              onCopy={onCopy}
            />
          ))}
        </ol>
      )}
    </div>
  );
}

function StepRow({
  step,
  detail,
  events,
  outputs,
  record,
  open,
  copiedKey,
  onCopy,
}: {
  step: RunStep;
  detail: NodeState | undefined;
  events: StreamEvent[];
  outputs: ArtifactItem[];
  record: ArtifactItem[];
  open: boolean;
  copiedKey: string | null;
  onCopy: CopyFn;
}) {
  const [viewing, setViewing] = useState<ArtifactItem | null>(null);
  const inputs = record.filter((a) => a.filename !== 'output.log');
  const logFile = record.find((a) => a.filename === 'output.log');
  const structured = detail?.outputs && Object.keys(detail.outputs).length > 0;
  const reached = step.status !== 'pending' && step.status !== 'skipped';

  return (
    <li className={`run-step run-step-${step.status}`}>
      <span className={`status-dot ${STEP_TONE[step.status] ?? 'status-dot-idle'}`} />
      <span className="run-step-name mono">{step.id}</span>
      <span className="run-step-status">{step.status}</span>
      {step.duration_ms !== null && step.duration_ms !== undefined && (
        <span className="text-xs text-muted mono">{formatDuration(step.duration_ms)}</span>
      )}
      {step.requires_approval && <span className="badge badge-warning">gate</span>}
      {step.exit_code !== null && step.exit_code !== undefined && (
        <span className={`badge ${step.exit_code === 0 ? 'badge-success' : 'badge-error'}`}>
          exit {step.exit_code}
        </span>
      )}
      {step.artifact_count > 0 && (
        <span className="badge badge-info">
          {step.artifact_count} {step.artifact_count === 1 ? 'artifact' : 'artifacts'}
        </span>
      )}

      {reached && (
        <details className="run-step-detail" open={open}>
          <summary>
            detail
            {events.length > 0 && (
              <span className="run-step-detail-count">{events.length} log lines</span>
            )}
          </summary>
          <div className="run-step-detail-body">
            {step.error && (
              <section className="run-step-section run-step-error">
                <h4 className="run-step-section-title">Error</h4>
                <pre className="run-step-error-text">{step.error}</pre>
                {step.traceback && (
                  <details className="disclosure">
                    <summary>Traceback</summary>
                    <pre className="disclosure-body">{step.traceback}</pre>
                  </details>
                )}
              </section>
            )}

            <section className="run-step-section">
              <h4 className="run-step-section-title">
                Log
                {logFile && (
                  <button
                    type="button"
                    className="btn-copy"
                    onClick={() => setViewing(logFile)}
                  >
                    full output.log ({formatBytes(logFile.size)})
                  </button>
                )}
              </h4>
              {events.length > 0 ? (
                <div className="run-step-log">
                  {events.map((ev, idx) => (
                    <div
                      key={ev.id ?? idx}
                      className={`run-step-log-line ${isErrorEvent(ev) ? 'run-step-log-error' : ''}`}
                    >
                      <span className="event-log-time">{formatClock(ev.at)}</span>
                      <span>{ev.data}</span>
                    </div>
                  ))}
                </div>
              ) : detail?.output ? (
                <pre className="run-step-output">{detail.output}</pre>
              ) : (
                <p className="text-muted text-sm">No log lines recorded for this step.</p>
              )}
            </section>

            {inputs.length > 0 && (
              <section className="run-step-section">
                <h4 className="run-step-section-title">Input</h4>
                <FileList items={inputs} viewing={viewing} onView={setViewing} />
              </section>
            )}

            <section className="run-step-section">
              <h4 className="run-step-section-title">Output</h4>
              {outputs.length > 0 ? (
                <FileList items={outputs} viewing={viewing} onView={setViewing} />
              ) : (
                <p className="text-muted text-sm">No artifacts stored.</p>
              )}
              {structured && (
                <details className="disclosure">
                  <summary>Structured outputs</summary>
                  <pre className="disclosure-body">
                    {JSON.stringify(detail!.outputs, null, 2)}
                  </pre>
                </details>
              )}
            </section>

            {viewing && (
              <ArtifactViewer
                key={viewing.url}
                item={viewing}
                onClose={() => setViewing(null)}
                copiedKey={copiedKey}
                onCopy={onCopy}
              />
            )}

            <StepMeta step={step} detail={detail} />
          </div>
        </details>
      )}
    </li>
  );
}

function FileList({
  items,
  viewing,
  onView,
}: {
  items: ArtifactItem[];
  viewing: ArtifactItem | null;
  onView: (item: ArtifactItem) => void;
}) {
  return (
    <ul className="chip-list">
      {items.map((item) => {
        const active = viewing?.url === item.url;
        return (
          <li key={item.url}>
            <button
              type="button"
              className={`chip chip-button ${active ? 'chip-active' : ''}`}
              onClick={() => onView(item)}
              title={`Open ${item.filename}`}
            >
              {item.filename}
              <span className="chip-meta">{formatBytes(item.size)}</span>
            </button>
          </li>
        );
      })}
    </ul>
  );
}

function StepMeta({ step, detail }: { step: RunStep; detail: NodeState | undefined }) {
  const rows: [string, string | null | undefined][] = [
    ['started', step.started_at ? new Date(step.started_at).toLocaleString() : null],
    ['finished', step.finished_at ? new Date(step.finished_at).toLocaleString() : null],
    ['workspace', detail?.workspace],
    ...(detail?.repos ?? []).map(
      (r): [string, string] => [
        `repo ${r.name}`,
        `${r.repo} @ ${r.ref}${r.base_sha ? ` (${r.base_sha.slice(0, 10)})` : ''}`,
      ]
    ),
    ['commit', detail?.commit],
  ];
  const links: [string, string][] = [];
  if (detail?.commit_url) links.push(['commit', detail.commit_url]);
  if (detail?.pr_url) links.push(['pull request', detail.pr_url]);

  const shown = rows.filter(([, v]) => v);
  if (shown.length === 0 && links.length === 0) return null;

  return (
    <section className="run-step-section">
      <dl className="kv-table">
        {shown.map(([key, value]) => (
          <div key={key} className="kv-row">
            <dt className="kv-key">{key}</dt>
            <dd className="kv-value">{value}</dd>
          </div>
        ))}
        {links.map(([label, href]) => (
          <div key={label} className="kv-row">
            <dt className="kv-key">{label}</dt>
            <dd className="kv-value">
              <a className="link" href={href} target="_blank" rel="noreferrer">
                {href}
              </a>
            </dd>
          </div>
        ))}
      </dl>
    </section>
  );
}
