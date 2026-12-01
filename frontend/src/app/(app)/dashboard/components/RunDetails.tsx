import { API_BASE } from '@/lib/api';
import { shortId, type CopyFn, type RunState } from '../lib';
import { Endpoint } from './Endpoint';

/* Run-level metadata: the identifiers and timestamps you need to follow up on
   a run from the CLI or the database. Empty values print as their JSON form so
   "not set" is never confused with "not shown". */
export default function RunDetails({
  run,
  onRefresh,
  copiedKey,
  onCopy,
}: {
  run: RunState;
  onRefresh: () => void;
  copiedKey: string | null;
  onCopy: CopyFn;
}) {
  const rows: [string, string | null][] = [
    ['thread_id', run.thread_id],
    ['workflow_id', run.workflow_id],
    ['status', run.status],
    ['graph_status', run.graph_status],
    ['current_step', run.current_step],
    ['next', run.next.length ? run.next.join(', ') : null],
    ['approval_status', run.approval_status],
    ['reviewed_by', run.approval_reviewer],
    ['review_note', run.approval_comment],
    ['created', run.created_at],
    ['completed', run.completed_at],
    ['pr_url', run.pr_url],
  ];

  /* What the run was started with. A missing incident or an empty title shows
     up here, which explains a prompt that reads `""`. */
  const { incident, ...inputs } = run.inputs ?? {};
  const inputRows = Object.entries(inputs).map(
    ([key, value]): [string, string] => [
      key,
      typeof value === 'string' ? value : JSON.stringify(value),
    ]
  );

  return (
    <div className="run-details">
      <div className="row gap-2 items-center flex-wrap">
        <Endpoint
          method="GET"
          path={`/workflows/${run.thread_id}/state`}
          copyValue={`curl ${API_BASE}/workflows/${run.thread_id}/state`}
          copyKey="state"
          copiedKey={copiedKey}
          onCopy={onCopy}
        />
        <div className="panel-toolbar-spacer" />
        <button className="btn btn-secondary btn-sm" onClick={onRefresh}>
          Refresh
        </button>
      </div>

      <dl className="kv-table">
        {rows.map(([key, value]) => (
          <div key={key} className="kv-row">
            <dt className="kv-key">{key}</dt>
            <dd className={`kv-value ${value ? '' : 'kv-value-empty'}`}>
              {value || (key === 'next' ? '[]' : 'null')}
            </dd>
          </div>
        ))}
      </dl>

      <h4 className="run-step-section-title">Run inputs</h4>
      {inputRows.length === 0 ? (
        <p className="text-muted text-sm">This run was started without inputs.</p>
      ) : (
        <dl className="kv-table">
          {inputRows.map(([key, value]) => (
            <div key={key} className="kv-row">
              <dt className="kv-key">{key}</dt>
              <dd className={`kv-value ${value ? '' : 'kv-value-empty'}`}>
                {value || '""'}
              </dd>
            </div>
          ))}
        </dl>
      )}

      <h4 className="run-step-section-title">Incident</h4>
      {incident ? (
        <pre className="run-step-output">{JSON.stringify(incident, null, 2)}</pre>
      ) : (
        <p className="text-muted text-sm">
          No incident. The run was started by hand, not by an alert, so
          incident fields in prompts render empty.
        </p>
      )}

      <details className="disclosure">
        <summary>
          Raw response
          <span className="disclosure-count">
            GET /workflows/{shortId(run.thread_id)}/state
          </span>
        </summary>
        <pre className="disclosure-body">{JSON.stringify(run, null, 2)}</pre>
      </details>
    </div>
  );
}
