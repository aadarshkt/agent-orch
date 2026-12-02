import Link from 'next/link';
import { ApiError } from '@/lib/api';

/* What to show instead of data: loading, a missing key, a route that is not
   built yet, or a real error. Renders nothing once there is data. */
export default function ApiState({
  loading,
  error,
  hasData,
}: {
  loading: boolean;
  error: Error | null;
  hasData: boolean;
}) {
  if (hasData) return null;
  if (error instanceof ApiError && error.status === 401) {
    return (
      <div className="alert alert-warning">
        No valid API key. <Link className="link" href="/settings">Add one in Settings</Link>.
      </div>
    );
  }
  if (error instanceof ApiError && error.notBuilt) {
    return (
      <div className="alert alert-info">
        This backend route is scaffolded but not built yet: <span className="mono">{error.message}</span>
      </div>
    );
  }
  if (error) return <div className="alert alert-error">{error.message}</div>;
  if (loading) return <p className="page-loading text-sm text-muted">Loading...</p>;
  return null;
}
