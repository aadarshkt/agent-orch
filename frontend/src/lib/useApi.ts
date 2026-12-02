'use client';

import { useCallback, useEffect, useState } from 'react';
import { ApiError, apiFetch } from './api';

export interface ApiResult<T> {
  data: T | null;
  error: ApiError | Error | null;
  loading: boolean;
  reload: () => void;
}

/* GET `path` on mount and every `pollMs` (0 = once). A null path waits. */
export function useApi<T>(path: string | null, pollMs = 0): ApiResult<T> {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<ApiError | Error | null>(null);
  const [loading, setLoading] = useState(path !== null);
  const [tick, setTick] = useState(0);
  const reload = useCallback(() => setTick((t) => t + 1), []);

  useEffect(() => {
    if (!path) return;
    let cancelled = false;
    const load = () =>
      apiFetch<T>(path)
        .then((d) => {
          if (cancelled) return;
          setData(d);
          setError(null);
        })
        .catch((e: unknown) => {
          if (!cancelled) setError(e instanceof Error ? e : new Error(String(e)));
        })
        .finally(() => {
          if (!cancelled) setLoading(false);
        });
    load();
    const timer = pollMs > 0 ? window.setInterval(load, pollMs) : undefined;
    return () => {
      cancelled = true;
      if (timer) window.clearInterval(timer);
    };
  }, [path, pollMs, tick]);

  return { data, error, loading, reload };
}
