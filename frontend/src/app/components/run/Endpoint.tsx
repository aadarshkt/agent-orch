import type { CopyFn } from '@/lib/format';

export function CopyButton({
  value,
  copyKey,
  label,
  title,
  copiedKey,
  onCopy,
}: {
  value: string;
  copyKey: string;
  label: string;
  title?: string;
  copiedKey: string | null;
  onCopy: CopyFn;
}) {
  const copied = copiedKey === copyKey;
  return (
    <button
      type="button"
      className={`btn-copy ${copied ? 'btn-copy-copied' : ''}`}
      onClick={() => onCopy(value, copyKey)}
      title={title ?? value}
    >
      {copied ? 'copied' : label}
    </button>
  );
}

export function Endpoint({
  method,
  path,
  copyValue,
  copyKey,
  copiedKey,
  onCopy,
  copyLabel = 'curl',
  displayPath,
  stacked = false,
}: {
  method: 'GET' | 'POST';
  path: string;
  copyValue: string;
  copyKey: string;
  copiedKey: string | null;
  onCopy: CopyFn;
  copyLabel?: string;
  /* Abbreviated form for narrow containers. The full path stays in the tooltip
     and in the copied command, so nothing is hidden by the shortening. */
  displayPath?: string;
  /* Give the path its own full-width line instead of sharing one with the
     method chip and the copy control. */
  stacked?: boolean;
}) {
  return (
    <div className={`endpoint ${stacked ? 'endpoint-wrap' : ''}`}>
      <span
        className={`endpoint-method endpoint-method-${method.toLowerCase()}`}
      >
        {method}
      </span>
      <span className="endpoint-path" title={path}>
        {displayPath ?? path}
      </span>
      <CopyButton
        value={copyValue}
        copyKey={copyKey}
        label={copyLabel}
        copiedKey={copiedKey}
        onCopy={onCopy}
      />
    </div>
  );
}
