import type { RunFailure } from '../lib';

/* The one line to read first when a run went wrong: which step broke and the
   error it raised. Later steps (a postmortem, a notify) ran on its fallout, so
   the run is failed even when they succeeded. */
export default function FailureSummary({
  failure,
  onViewStep,
}: {
  failure: RunFailure;
  onViewStep: (step: string) => void;
}) {
  return (
    <div className="alert alert-error failure-summary">
      <div className="failure-summary-text">
        <span>
          Failed at <strong className="mono">{failure.step}</strong>
        </span>
        <span className="failure-summary-error mono">{failure.error}</span>
      </div>
      <button
        type="button"
        className="btn btn-secondary btn-sm"
        onClick={() => onViewStep(failure.step)}
      >
        View step
      </button>
    </div>
  );
}
