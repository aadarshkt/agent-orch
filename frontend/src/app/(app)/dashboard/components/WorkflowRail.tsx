import type { Workflow } from '../lib';

/* The left-hand index of workflows. Rows stay one line tall so a long list
   scrolls inside the rail rather than pushing the run view off screen. */
export default function WorkflowRail({
  workflows,
  query,
  onQuery,
  selectedId,
  executingId,
  onSelect,
}: {
  workflows: Workflow[];
  query: string;
  onQuery: (value: string) => void;
  selectedId: string | null;
  executingId: string | null;
  onSelect: (id: string) => void;
}) {
  const needle = query.trim().toLowerCase();
  const visible = needle
    ? workflows.filter(
        (w) =>
          w.name.toLowerCase().includes(needle) ||
          (w.description || '').toLowerCase().includes(needle) ||
          w.id.toLowerCase().includes(needle)
      )
    : workflows;

  return (
    <aside className="dash-rail panel">
      <div className="dash-rail-head">
        <input
          type="search"
          className="filter-input"
          value={query}
          onChange={(e) => onQuery(e.target.value)}
          placeholder="filter workflows..."
          aria-label="Filter workflows"
        />
        <span className="filter-count">
          {visible.length}/{workflows.length}
        </span>
      </div>

      {visible.length === 0 ? (
        <p className="dash-rail-empty text-muted text-sm">
          No workflow matches <span className="mono">{query}</span>.
        </p>
      ) : (
        <ul className="dash-rail-list">
          {visible.map((w) => (
            <li key={w.id}>
              <button
                type="button"
                className={`dash-rail-item ${
                  selectedId === w.id ? 'dash-rail-item-active' : ''
                }`}
                aria-current={selectedId === w.id}
                onClick={() => onSelect(w.id)}
                title={w.description || w.name}
              >
                {executingId === w.id && (
                  <span className="status-dot status-dot-live" />
                )}
                <span className="dash-rail-item-name">{w.name}</span>
                <span className="dash-rail-item-meta">
                  {w.hitl_enabled && (
                    <span className="badge badge-warning">hitl</span>
                  )}
                  <span className="mono">{w.node_count}</span>
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </aside>
  );
}
