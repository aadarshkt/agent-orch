import type { RunStep } from '../lib';

/* The gate lives with the run's own state, so it stays put across reloads and
   can be acted on later by whoever opens the run. */
export default function ReviewGate({
  pendingStep,
  reviewerName,
  onReviewerName,
  reviewComment,
  onReviewComment,
  reviewing,
  onSubmit,
}: {
  pendingStep: RunStep | undefined;
  reviewerName: string;
  onReviewerName: (value: string) => void;
  reviewComment: string;
  onReviewComment: (value: string) => void;
  reviewing: 'approve' | 'reject' | null;
  onSubmit: (decision: 'approve' | 'reject') => void;
}) {
  return (
    <div className="review-gate">
      <div className="review-gate-head">
        <span className="review-gate-title">
          Waiting for a decision
          {pendingStep ? (
            <span className="review-gate-step mono">
              at step {pendingStep.index + 1} · {pendingStep.id}
            </span>
          ) : null}
        </span>
        <span className="text-xs text-muted">
          Approving runs the step. Rejecting ends the run — nothing after this
          point executes.
        </span>
      </div>

      <div className="review-gate-fields">
        <label className="review-field">
          <span className="review-field-label">Your name</span>
          <input
            className="input"
            value={reviewerName}
            onChange={(e) => onReviewerName(e.target.value)}
            placeholder="optional"
            disabled={reviewing !== null}
          />
        </label>
        <label className="review-field">
          <span className="review-field-label">
            {pendingStep?.id ? `Notes on ${pendingStep.id}` : 'Notes'}
          </span>
          <input
            className="input"
            value={reviewComment}
            onChange={(e) => onReviewComment(e.target.value)}
            placeholder="What did you check, and why?"
            disabled={reviewing !== null}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && reviewing === null) onSubmit('approve');
            }}
          />
        </label>
      </div>

      <div className="review-gate-actions">
        <button
          className="btn btn-success btn-sm"
          onClick={() => onSubmit('approve')}
          disabled={reviewing !== null}
        >
          {reviewing === 'approve' ? 'Resuming...' : 'Approve & resume'}
        </button>
        <button
          className="btn btn-danger btn-sm"
          onClick={() => onSubmit('reject')}
          disabled={reviewing !== null}
        >
          {reviewing === 'reject' ? 'Rejecting...' : 'Reject'}
        </button>
        {reviewing !== null && (
          <span className="text-xs text-muted">Recording decision...</span>
        )}
      </div>
    </div>
  );
}
