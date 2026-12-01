import { useState, type Ref } from 'react';
import { API_BASE } from '@/lib/api';
import { formatClock, isErrorEvent, type CopyFn, type StreamEvent } from '../lib';
import { CopyButton, Endpoint } from './Endpoint';

export default function EventLog({
  threadId,
  events,
  nodes,
  hasLiveStream,
  follow,
  onToggleFollow,
  onClear,
  logRef,
  onLogScroll,
  copiedKey,
  onCopy,
}: {
  threadId: string;
  events: StreamEvent[];
  /* Step ids in graph order, for the node filter. */
  nodes: string[];
  hasLiveStream: boolean;
  follow: boolean;
  onToggleFollow: () => void;
  onClear: () => void;
  logRef: Ref<HTMLDivElement>;
  onLogScroll: () => void;
  copiedKey: string | null;
  onCopy: CopyFn;
}) {
  const [nodeFilter, setNodeFilter] = useState('');
  const [errorsOnly, setErrorsOnly] = useState(false);
  const shown = events.filter(
    (ev) => (!nodeFilter || ev.node === nodeFilter) && (!errorsOnly || isErrorEvent(ev))
  );
  const errorCount = events.filter(isErrorEvent).length;

  return (
    <div className="dash-live">
      <div className="panel-toolbar">
        <Endpoint
          method="GET"
          path={`/events/stream?thread_id=${threadId}`}
          copyValue={`curl -N "${API_BASE}/events/stream?thread_id=${threadId}"`}
          copyKey="stream"
          copiedKey={copiedKey}
          onCopy={onCopy}
        />
        <div className="panel-toolbar-spacer" />
        <select
          className="event-log-filter"
          value={nodeFilter}
          onChange={(e) => setNodeFilter(e.target.value)}
          aria-label="Filter by step"
        >
          <option value="">all steps</option>
          {nodes.map((n) => (
            <option key={n} value={n}>
              {n}
            </option>
          ))}
        </select>
        <button
          type="button"
          className={`btn-icon ${errorsOnly ? 'btn-icon-active' : ''}`}
          onClick={() => setErrorsOnly((v) => !v)}
          title="Show only error events"
        >
          errors {errorCount}
        </button>
        {shown.length > 0 && (
          <CopyButton
            value={shown
              .map(
                (ev) =>
                  `${formatClock(ev.at)}  ${ev.event}  ${ev.node ?? '-'}  ${ev.data}`
              )
              .join('\n')}
            copyKey="events"
            label="copy all"
            title="Copy the events shown as text"
            copiedKey={copiedKey}
            onCopy={onCopy}
          />
        )}
        <button
          type="button"
          className={`btn-icon ${follow ? 'btn-icon-active' : ''}`}
          onClick={onToggleFollow}
          title="Follow the tail of the stream"
        >
          {follow ? 'following' : 'paused'}
        </button>
        <button
          type="button"
          className="btn-icon"
          onClick={onClear}
          disabled={events.length === 0}
          title="Clear the view. Reopening the run replays the full log."
        >
          clear
        </button>
      </div>

      <div
        className="event-log"
        ref={logRef}
        onScroll={onLogScroll}
        role="log"
        aria-live="polite"
        aria-label="Workflow event stream"
      >
        {shown.length === 0 ? (
          <span className="event-log-placeholder">
            {events.length > 0
              ? 'No events match the filter.'
              : hasLiveStream
                ? 'Waiting for events...'
                : 'No events recorded for this run.'}
          </span>
        ) : (
          shown.map((ev, idx) => (
            <div
              key={ev.id ?? idx}
              className={`event-log-entry event-${ev.event} ${isErrorEvent(ev) ? 'event-error' : ''}`}
            >
              <span className="event-log-time" title={new Date(ev.at).toISOString()}>
                {formatClock(ev.at)}
              </span>
              <span className="event-log-type" title={ev.event}>
                {ev.event}
              </span>
              <span className="event-log-node">{ev.node ?? ''}</span>
              <span className="event-log-data">{ev.data}</span>
            </div>
          ))
        )}
      </div>
    </div>
  );
}
