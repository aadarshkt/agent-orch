'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import { useEventStream } from '@/lib/useEventStream';
import EventLog from './EventLog';

/* A trial's live log: its event stream in the EventLog panel, following the
   tail until the reader scrolls up. */
export default function TrialLog({ trialId }: { trialId: string }) {
  const streamPath = `/trials/${trialId}/events`;
  const { events, live, error, clear } = useEventStream(streamPath);
  const [follow, setFollow] = useState(true);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const logRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const el = logRef.current;
    if (follow && el) el.scrollTop = el.scrollHeight;
  }, [events, follow]);

  const onLogScroll = useCallback(() => {
    const el = logRef.current;
    if (!el) return;
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
    setFollow(atBottom);
  }, []);

  const onCopy = useCallback((value: string, key: string) => {
    void navigator.clipboard?.writeText(value).then(() => {
      setCopiedKey(key);
      setTimeout(() => setCopiedKey((k) => (k === key ? null : k)), 1500);
    });
  }, []);

  const sources = Array.from(new Set(events.map((e) => e.source).filter((s): s is string => !!s))).sort();

  return (
    <>
      {error && <p className="text-sm text-muted mb-2">Log stream: {error}</p>}
      <EventLog
        streamPath={streamPath}
        events={events}
        sources={sources}
        hasLiveStream={live}
        follow={follow}
        onToggleFollow={() => setFollow((f) => !f)}
        onClear={clear}
        logRef={logRef}
        onLogScroll={onLogScroll}
        copiedKey={copiedKey}
        onCopy={onCopy}
      />
    </>
  );
}
