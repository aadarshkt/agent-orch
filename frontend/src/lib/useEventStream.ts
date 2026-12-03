'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import { API_BASE, getApiKey } from '@/lib/api';
import { parseStreamEvent, type StreamEvent } from '@/lib/format';

/* Follows a Server-Sent Events route such as /trials/<id>/events.

   EventSource can't send an Authorization header, so this reads the stream
   with fetch. A dropped connection is resumed from the last event id
   (Last-Event-ID), and the server ends the stream with an `end` event once
   the trial is finished; after that, nothing reconnects. Mount it with a
   React key per path, so a new path starts from an empty log. */
export function useEventStream(path: string) {
  const [events, setEvents] = useState<StreamEvent[]>([]);
  const [live, setLive] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const lastId = useRef<number | null>(null);

  useEffect(() => {
    const abort = new AbortController();
    let ended = false;
    lastId.current = null;

    async function connect() {
      const headers = new Headers({ Accept: 'text/event-stream' });
      const key = getApiKey();
      if (key) headers.set('Authorization', `Bearer ${key}`);
      if (lastId.current !== null) headers.set('Last-Event-ID', String(lastId.current));
      const res = await fetch(`${API_BASE}${path}`, { headers, signal: abort.signal });
      if (!res.ok || !res.body) {
        throw new Error(res.status === 501 ? 'not built yet' : `HTTP ${res.status}`);
      }
      setLive(true);
      setError(null);
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      let buffer = '';
      let eventName = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (done) return;
        buffer += value;
        let newline: number;
        while ((newline = buffer.indexOf('\n')) >= 0) {
          const line = buffer.slice(0, newline).replace(/\r$/, '');
          buffer = buffer.slice(newline + 1);
          if (line === '') {
            eventName = '';
          } else if (line.startsWith('event: ')) {
            eventName = line.slice(7);
            if (eventName === 'end') {
              ended = true;
              return;
            }
          } else if (line.startsWith('data: ') && eventName === '') {
            try {
              const ev = parseStreamEvent(line.slice(6));
              if (ev.id !== null) lastId.current = ev.id;
              setEvents((prev) => [...prev, ev]);
            } catch {
              /* A malformed event is skipped, not fatal. */
            }
          }
        }
      }
    }

    (async () => {
      let failures = 0;
      while (!ended && !abort.signal.aborted) {
        try {
          await connect();
          failures = 0;
        } catch (e) {
          if (abort.signal.aborted) return;
          failures += 1;
          setError(e instanceof Error ? e.message : String(e));
          if (failures >= 5) break;
        } finally {
          setLive(false);
        }
        if (!ended) await new Promise((r) => setTimeout(r, Math.min(1000 * 2 ** failures, 15000)));
      }
    })();

    return () => abort.abort();
  }, [path]);

  const clear = useCallback(() => setEvents([]), []);
  return { events, live, error, clear };
}
