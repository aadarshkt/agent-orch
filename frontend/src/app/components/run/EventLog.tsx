import { useState, type Ref } from 'react';
import { API_BASE } from '@/lib/api';
import { formatClock, isErrorEvent, type CopyFn, type StreamEvent } from '@/lib/format';
import { CopyButton, Endpoint } from './Endpoint';

export default function EventLog({
  streamPath,
  events,
  sources,
  hasLiveStream,
  follow,
  onToggleFollow,
  onClear,
  logRef,
  onLogScroll,
  copiedKey,
  onCopy,
}: {
  /* API path of the SSE stream, e.g. /trials/<id>/events. */
  streamPath: string;
  events: StreamEvent[];
  /* Event sources (runner, sandbox, gateway) for the filter. */
  sources: string[];
  hasLiveStream: boolean;
  follow: boolean;
  onToggleFollow: () => void;
  onClear: () => void;
  logRef: Ref<HTMLDivElement>;
  onLogScroll: () => void;
  copiedKey: string | null;
  onCopy: CopyFn;
}) {
  const [sourceFilter, setSourceFilter] = useState('');
  const [errorsOnly, setErrorsOnly] = useState(false);
  const shown = events.filter(
    (ev) => (!sourceFilter || ev.source === sourceFilter) && (!errorsOnly || isErrorEvent(ev))
  );
  const errorCount = events.filter(isErrorEvent).length;

  return (
    <div className="dash-live">
      <div className="panel-toolbar">
        <Endpoint
          method="GET"
          path={streamPath}
          copyValue={`curl -N -H "Authorization: Bearer $ORCH_API_KEY" "${API_BASE}${streamPath}"`}
          copyKey="stream"
          copiedKey={copiedKey}
          onCopy={onCopy}
        />
        <div className="panel-toolbar-spacer" />
        <select
          className="event-log-filter"
          value={sourceFilter}
          onChange={(e) => setSourceFilter(e.target.value)}
          aria-label="Filter by source"
        >
          <option value="">all sources</option>
          {sources.map((n) => (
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
                  `${formatClock(ev.at)}  ${ev.event}  ${ev.source ?? '-'}  ${ev.data}`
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
          title="Clear the view. Reopening the trial replays the full log."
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
        aria-label="Trial event stream"
      >
        {shown.length === 0 ? (
          <span className="event-log-placeholder">
            {events.length > 0
              ? 'No events match the filter.'
              : hasLiveStream
                ? 'Waiting for events...'
                : 'No events recorded for this trial.'}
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
              <span className="event-log-node">{ev.source ?? ''}</span>
              <span className="event-log-data">{ev.data}</span>
            </div>
          ))
        )}
      </div>
    </div>
  );
}
