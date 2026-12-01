import { useEffect, useState } from 'react';
import { API_BASE } from '@/lib/api';
import { errorMessage, formatBytes, type ArtifactItem, type CopyFn } from '../lib';
import { CopyButton } from './Endpoint';

/* Opens one stored artifact as text, in place. Fetched through `?inline=1` so
   even an S3-backed artifact comes back as bytes rather than a redirect.
   Render it with `key={item.url}` so opening another file starts fresh. */
export default function ArtifactViewer({
  item,
  onClose,
  copiedKey,
  onCopy,
}: {
  item: ArtifactItem;
  onClose: () => void;
  copiedKey: string | null;
  onCopy: CopyFn;
}) {
  const [content, setContent] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    fetch(`${API_BASE}${item.url}?inline=1`)
      .then(async (res) => {
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const text = await res.text();
        if (!cancelled) setContent(text);
      })
      .catch((e) => {
        if (!cancelled) setError(errorMessage(e));
      });
    return () => {
      cancelled = true;
    };
  }, [item.url]);

  const key = `artifact-${item.node_id}-${item.filename}`;

  return (
    <div className="artifact-viewer">
      <div className="artifact-viewer-head">
        <span className="mono text-sm">
          {item.node_id}/{item.filename}
        </span>
        <span className="text-xs text-muted">{formatBytes(item.size)}</span>
        <div className="panel-toolbar-spacer" />
        {content !== null && (
          <CopyButton
            value={content}
            copyKey={key}
            label="copy"
            title="Copy the file's contents"
            copiedKey={copiedKey}
            onCopy={onCopy}
          />
        )}
        <a className="btn-copy" href={`${API_BASE}${item.url}`} download>
          download
        </a>
        <button type="button" className="btn-copy" onClick={onClose}>
          close
        </button>
      </div>
      {error ? (
        <p className="text-sm artifact-viewer-error">Could not load: {error}</p>
      ) : content === null ? (
        <p className="text-sm text-muted">Loading...</p>
      ) : (
        <pre className="run-step-output artifact-viewer-body">
          {content || '(empty file)'}
        </pre>
      )}
    </div>
  );
}
