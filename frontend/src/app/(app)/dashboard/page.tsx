'use client';

import { useState, useEffect, useRef } from 'react';
import Link from 'next/link';
import { API_BASE } from '@/lib/api';
import {
  errorMessage,
  formatTime,
  parseStreamEvent,
  runSteps,
  shortId,
  statusBadge,
  statusDot,
  type ArtifactItem,
  type RunState,
  type RunSummary,
  type StreamEvent,
  type Workflow,
} from './lib';
import { CopyButton, Endpoint } from './components/Endpoint';
import WorkflowRail from './components/WorkflowRail';
import ReviewGate from './components/ReviewGate';
import EventLog from './components/EventLog';
import RunSteps from './components/RunSteps';
import RunDetails from './components/RunDetails';
import FailureSummary from './components/FailureSummary';

type Tab = 'live' | 'steps' | 'details';

export default function Dashboard() {
  const [workflows, setWorkflows] = useState<Workflow[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [query, setQuery] = useState('');
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [tab, setTab] = useState<Tab>('steps');

  // Execution state
  const [executingId, setExecutingId] = useState<string | null>(null);
  const [threadId, setThreadId] = useState<string | null>(null);
  /* The workflow the run in view belongs to. The run panel only shows it while
     that workflow is selected, so browsing the rail never mislabels a run. */
  const [runWorkflowId, setRunWorkflowId] = useState<string | null>(null);
  const [events, setEvents] = useState<StreamEvent[]>([]);
  /* Which verdict is in flight, so both buttons can disable together. */
  const [reviewing, setReviewing] = useState<'approve' | 'reject' | null>(null);
  const [reviewComment, setReviewComment] = useState('');
  const [reviewerName, setReviewerName] = useState('');
  /* The thread the currently open SSE stream belongs to. Every opened run gets
     one: the server replays a run's stored history, then follows it if live. */
  const [streamedThreadId, setStreamedThreadId] = useState<string | null>(null);
  const eventSourceRef = useRef<EventSource | null>(null);
  /* Highest event id shown, so a reconnect never duplicates a row. */
  const lastEventIdRef = useRef(0);

  // Persisted run outputs (read from the checkpointer)
  const [runs, setRuns] = useState<Record<string, RunSummary[]>>({});
  const [runState, setRunState] = useState<RunState | null>(null);
  const [stateLoading, setStateLoading] = useState(false);
  const [artifacts, setArtifacts] = useState<ArtifactItem[]>([]);
  /* A step to open in the Steps tab, set from the failure banner. */
  const [focusStep, setFocusStep] = useState<string | null>(null);

  // Console affordances
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [follow, setFollow] = useState(true);
  const copyTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const logRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    async function loadWorkflows() {
      try {
        const res = await fetch(`${API_BASE}/workflows/`);
        if (!res.ok) throw new Error('Failed to fetch workflows');
        const data: Workflow[] = await res.json();
        setWorkflows(data);
        if (data.length > 0) {
          setSelectedId(data[0].id);
          loadRuns(data[0].id);
        }
      } catch (e) {
        setError(errorMessage(e));
      } finally {
        setLoading(false);
      }
    }
    loadWorkflows();
    return () => {
      eventSourceRef.current?.close();
      if (copyTimer.current) clearTimeout(copyTimer.current);
    };
  }, []);

  // Tail the log, unless the reader has scrolled up to look at something.
  useEffect(() => {
    if (!follow) return;
    const el = logRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [events, follow, tab]);

  function onLogScroll() {
    const el = logRef.current;
    if (!el) return;
    const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
    setFollow(distanceFromBottom < 24);
  }

  async function copyText(value: string, key: string) {
    try {
      await navigator.clipboard.writeText(value);
    } catch {
      // Clipboard access can be denied; the value is still selectable on screen.
      return;
    }
    setCopiedKey(key);
    if (copyTimer.current) clearTimeout(copyTimer.current);
    copyTimer.current = setTimeout(() => setCopiedKey(null), 1400);
  }

  async function loadRuns(workflowId: string) {
    try {
      const res = await fetch(`${API_BASE}/workflows/${workflowId}/executions`);
      if (!res.ok) throw new Error('Failed to fetch runs');
      const data: RunSummary[] = await res.json();
      setRuns((prev) => ({ ...prev, [workflowId]: data }));
    } catch (e) {
      setError(errorMessage(e));
    }
  }

  async function loadRunState(id: string) {
    setStateLoading(true);
    try {
      const [res, artifactRes] = await Promise.all([
        fetch(`${API_BASE}/workflows/${id}/state`),
        fetch(`${API_BASE}/workflows/${id}/artifacts`),
      ]);
      if (!res.ok) throw new Error('Failed to fetch run output');
      setRunState(await res.json());
      // Artifacts are extra detail; a run without any is not an error.
      setArtifacts(artifactRes.ok ? await artifactRes.json() : []);
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setStateLoading(false);
    }
  }

  /* Replays a run's event log from the start, then follows it while the run is
     live. The server closes a finished run's stream after its history; closing
     here as well stops EventSource from reconnecting to it. */
  function openStream(id: string, workflowId: string, live: boolean) {
    eventSourceRef.current?.close();
    setEvents([]);
    lastEventIdRef.current = 0;
    setStreamedThreadId(id);

    const es = new EventSource(`${API_BASE}/events/stream?thread_id=${id}`);
    es.onmessage = (e) => {
      const ev = parseStreamEvent(e.data);
      if (ev.event === 'ping') return;
      if (ev.id !== null) {
        if (ev.id <= lastEventIdRef.current) return;
        lastEventIdRef.current = ev.id;
      }
      setEvents((prev) => [...prev, ev]);

      const terminal = ['complete', 'error', 'rejected'].includes(ev.event);
      if (terminal) es.close();
      if (!live) return;
      // Keep the step view current as each step starts and settles.
      if (ev.event.startsWith('node_') || ev.event === 'review') loadRunState(id);
      if (terminal) {
        setExecutingId(null);
        setTab('steps');
        loadRunState(id);
        loadRuns(workflowId);
      }
    };
    es.onerror = () => {
      // A live run reconnects on its own; a finished one has nothing more.
      if (!live) es.close();
    };
    eventSourceRef.current = es;
  }

  function selectWorkflow(workflowId: string) {
    setSelectedId(workflowId);
    loadRuns(workflowId);
  }

  function openRun(workflowId: string, id: string) {
    const summary = (runs[workflowId] ?? []).find((r) => r.thread_id === id);
    const live = summary?.status === 'running' || summary?.status === 'paused';
    // Switching away stops following the executing run; reopening it resumes.
    if (executingId && id !== threadId) setExecutingId(null);
    setThreadId(id);
    setRunWorkflowId(workflowId);
    setTab('steps');
    setFocusStep(null);
    setRunState(null);
    setArtifacts([]);
    loadRunState(id);
    openStream(id, workflowId, live);
  }

  async function executeWorkflow(workflowId: string) {
    setExecutingId(workflowId);
    setRunWorkflowId(workflowId);
    setTab('live');
    setEvents([]);
    setThreadId(null);
    setStreamedThreadId(null);
    setRunState(null);
    setArtifacts([]);
    setFocusStep(null);
    setFollow(true);

    try {
      const res = await fetch(`${API_BASE}/workflows/${workflowId}/execute`, {
        method: 'POST',
      });
      if (!res.ok) {
        const data = await res.json();
        throw new Error(data.detail || 'Failed to execute workflow');
      }
      const data = await res.json();
      setThreadId(data.thread_id);
      loadRuns(workflowId);
      openStream(data.thread_id, workflowId, true);
    } catch (e) {
      setError(errorMessage(e));
      setExecutingId(null);
    }
  }

  /* Record a human verdict on a run paused at an approval gate.

     The gate is driven by the persisted execution row, never by the event
     stream: SSE has no replay buffer, so a reviewer who reloads the page
     mid-run would otherwise be told nothing is waiting. */
  async function submitReview(decision: 'approve' | 'reject') {
    if (!threadId) return;
    setReviewing(decision);
    try {
      const res = await fetch(`${API_BASE}/workflows/${threadId}/review`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          decision,
          comment: reviewComment.trim() || null,
          reviewer: reviewerName.trim() || null,
        }),
      });
      if (!res.ok) {
        const data = await res.json();
        throw new Error(data.detail || `Failed to ${decision} run`);
      }
      setReviewComment('');
      setRunState(null);
      // The verdict is durable now; re-read it rather than trusting the call.
      loadRunState(threadId);
      if (runState) loadRuns(runState.workflow_id);
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setReviewing(null);
    }
  }

  const lastEvent = events[events.length - 1];
  const isComplete = lastEvent?.event === 'complete';
  const isError = lastEvent?.event === 'error';
  const isRunning = executingId !== null;

  const selected = workflows.find((w) => w.id === selectedId) ?? null;
  const runList = selectedId ? runs[selectedId] ?? [] : [];
  const runIsHere = threadId !== null && runWorkflowId === selectedId;

  /* The gate is a property of the run, not of this page's event buffer. A run
     can be paused whether or not anyone is watching the stream. */
  const selectedRun = runState?.thread_id === threadId ? runState : null;
  const isPendingReview = runIsHere && runState?.status === 'paused';
  const pendingStep = isPendingReview
    ? selectedRun?.steps.find((s) => s.status === 'waiting')
    : undefined;

  /* Whether the open stream belongs to the run in view, i.e. whether an empty
     log means "nothing yet" rather than "not loaded". */
  const hasLiveStream = streamedThreadId !== null && streamedThreadId === threadId;

  const steps = runState ? runSteps(runState) : [];
  const stepsDone = steps.filter((s) => s.status === 'completed').length;

  const totalSteps = workflows.reduce((sum, w) => sum + (w.node_count || 0), 0);
  const hitlCount = workflows.filter((w) => w.hitl_enabled).length;

  if (loading) {
    return (
      <main className="container">
        <div className="page-loading">
          <div className="spinner" />
          <p>Loading run console...</p>
        </div>
      </main>
    );
  }

  return (
    <main className="dash-page">
      <div className="dash-header">
        <div className="dash-header-title">
          <h1 className="heading page-title">Dashboard</h1>
          {workflows.length > 0 && (
            <span className="dash-header-stats">
              {workflows.length} workflows · {totalSteps} steps · {hitlCount} hitl
              · runner {isRunning ? 'live' : 'idle'}
            </span>
          )}
        </div>
        <div className="row gap-2 flex-wrap">
          <a
            className="btn btn-secondary btn-sm"
            href={`${API_BASE}/docs`}
            target="_blank"
            rel="noreferrer"
          >
            API docs
          </a>
          <Link className="btn btn-primary btn-sm" href="/workflows/new">
            New workflow
          </Link>
        </div>
      </div>

      {error && (
        <div className="alert alert-error">
          <span className="flex-1">{error}</span>
          <button
            type="button"
            className="btn btn-ghost btn-sm"
            onClick={() => setError(null)}
          >
            Dismiss
          </button>
        </div>
      )}

      {workflows.length === 0 ? (
        <div className="empty-state">
          <h3>No workflows yet</h3>
          <p className="text-muted">
            <Link href="/agents" className="link">
              Create agents
            </Link>
            , then{' '}
            <Link href="/workflows/new" className="link">
              build a workflow
            </Link>{' '}
            to get started.
          </p>
        </div>
      ) : (
        <div className="dash-shell">
          <WorkflowRail
            workflows={workflows}
            query={query}
            onQuery={setQuery}
            selectedId={selectedId}
            executingId={executingId}
            onSelect={selectWorkflow}
          />

          {selected && (
            <section className="dash-detail panel">
              {/* ───── Selected workflow ───── */}
              <div className="dash-detail-head">
                <div className="dash-detail-title-row">
                  <div className="dash-detail-title">
                    <h2 className="panel-title">{selected.name}</h2>
                    <span className="badge badge-muted">
                      {selected.node_count} steps
                    </span>
                    {selected.hitl_enabled && (
                      <span className="badge badge-warning">hitl</span>
                    )}
                  </div>
                  <button
                    className="btn btn-primary btn-sm"
                    onClick={() => executeWorkflow(selected.id)}
                    disabled={isRunning}
                  >
                    {executingId === selected.id ? 'Running...' : 'Execute'}
                  </button>
                </div>
                {selected.description && (
                  <p className="dash-detail-desc text-muted text-sm">
                    {selected.description}
                  </p>
                )}
                <div className="dash-detail-endpoints">
                  <Endpoint
                    method="POST"
                    path={`/workflows/${selected.id}/execute`}
                    displayPath={`/workflows/${shortId(selected.id)}…/execute`}
                    copyValue={`curl -X POST ${API_BASE}/workflows/${selected.id}/execute`}
                    copyKey={`exec-${selected.id}`}
                    copiedKey={copiedKey}
                    onCopy={copyText}
                  />
                  <Endpoint
                    method="GET"
                    path={`/workflows/${selected.id}/executions`}
                    displayPath={`/workflows/${shortId(selected.id)}…/executions`}
                    copyValue={`curl ${API_BASE}/workflows/${selected.id}/executions`}
                    copyKey={`runs-${selected.id}`}
                    copiedKey={copiedKey}
                    onCopy={copyText}
                  />
                </div>

                {runList.length === 0 ? (
                  <p className="text-muted text-xs">
                    No runs recorded for this workflow yet.
                  </p>
                ) : (
                  <div className="run-strip" aria-label="Recent runs">
                    {runList.map((run) => {
                      const active = runIsHere && threadId === run.thread_id;
                      return (
                        <button
                          key={run.thread_id}
                          title={run.thread_id}
                          aria-current={active}
                          className={`run-item ${active ? 'run-item-active' : ''}`}
                          onClick={() => openRun(selected.id, run.thread_id)}
                        >
                          <span className={statusDot(run.status)} />
                          <span className="run-item-id">
                            {shortId(run.thread_id)}
                          </span>
                          <span className="run-item-meta">
                            <span className="run-item-status">{run.status}</span>
                            <span className="run-item-time">
                              {formatTime(run.created_at)}
                            </span>
                          </span>
                        </button>
                      );
                    })}
                  </div>
                )}
              </div>

              {isPendingReview && (
                <div className="dash-detail-gate">
                  <ReviewGate
                    pendingStep={pendingStep}
                    reviewerName={reviewerName}
                    onReviewerName={setReviewerName}
                    reviewComment={reviewComment}
                    onReviewComment={setReviewComment}
                    reviewing={reviewing}
                    onSubmit={submitReview}
                  />
                </div>
              )}

              {/* ───── Run view ───── */}
              {runIsHere && threadId ? (
                <>
                  {selectedRun?.failure && (
                    <div className="dash-detail-gate">
                      <FailureSummary
                        failure={selectedRun.failure}
                        onViewStep={(step) => {
                          setFocusStep(step);
                          setTab('steps');
                        }}
                      />
                    </div>
                  )}
                  <div className="dash-tabs" role="tablist">
                    <button
                      role="tab"
                      aria-selected={tab === 'live'}
                      className={`dash-tab ${tab === 'live' ? 'dash-tab-active' : ''}`}
                      onClick={() => setTab('live')}
                    >
                      {isRunning && <span className="status-dot status-dot-live" />}
                      Live
                    </button>
                    <button
                      role="tab"
                      aria-selected={tab === 'steps'}
                      className={`dash-tab ${tab === 'steps' ? 'dash-tab-active' : ''}`}
                      onClick={() => setTab('steps')}
                    >
                      Steps
                      {steps.length > 0 && (
                        <span className="dash-tab-count">
                          {stepsDone}/{steps.length}
                        </span>
                      )}
                    </button>
                    <button
                      role="tab"
                      aria-selected={tab === 'details'}
                      className={`dash-tab ${tab === 'details' ? 'dash-tab-active' : ''}`}
                      onClick={() => setTab('details')}
                    >
                      Details
                    </button>

                    <div className="dash-tabs-meta">
                      {runState && runState.thread_id === threadId ? (
                        <span className={statusBadge(runState.status)}>
                          {isPendingReview ? 'awaiting review' : runState.status}
                        </span>
                      ) : isComplete ? (
                        <span className="badge badge-success">completed</span>
                      ) : isError ? (
                        <span className="badge badge-error">error</span>
                      ) : null}
                      <span className="text-xs text-muted mono">
                        thread {shortId(threadId)}
                      </span>
                      <CopyButton
                        value={threadId}
                        copyKey="thread"
                        label="copy id"
                        copiedKey={copiedKey}
                        onCopy={copyText}
                      />
                    </div>
                  </div>

                  <div className="dash-tab-body" role="tabpanel">
                    {tab === 'live' ? (
                      <EventLog
                        threadId={threadId}
                        events={events}
                        nodes={steps.map((s) => s.id)}
                        hasLiveStream={hasLiveStream}
                        follow={follow}
                        onToggleFollow={() => setFollow((prev) => !prev)}
                        onClear={() => setEvents([])}
                        logRef={logRef}
                        onLogScroll={onLogScroll}
                        copiedKey={copiedKey}
                        onCopy={copyText}
                      />
                    ) : stateLoading && !runState ? (
                      <div className="page-loading">
                        <div className="spinner" />
                        <p>Loading run output...</p>
                      </div>
                    ) : !runState ? (
                      <p className="dash-tab-empty text-muted text-sm">
                        {isRunning
                          ? 'Steps appear as soon as the first one starts. Watch it under Live.'
                          : 'No output loaded for this run.'}
                      </p>
                    ) : tab === 'steps' ? (
                      <RunSteps
                        run={runState}
                        events={events}
                        artifacts={artifacts}
                        focusStep={focusStep}
                        copiedKey={copiedKey}
                        onCopy={copyText}
                      />
                    ) : (
                      <RunDetails
                        run={runState}
                        onRefresh={() => loadRunState(runState.thread_id)}
                        copiedKey={copiedKey}
                        onCopy={copyText}
                      />
                    )}
                  </div>
                </>
              ) : (
                <div className="dash-tab-empty text-muted text-sm">
                  {runWorkflowId && threadId && isRunning
                    ? 'Another workflow is running — select it in the list to watch it.'
                    : 'Execute this workflow, or pick a run above to inspect it.'}
                </div>
              )}
            </section>
          )}
        </div>
      )}
    </main>
  );
}
