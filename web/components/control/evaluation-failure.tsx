// #3263 — how a failing evaluation reads on the control page and on a row of
// the controls list.

import { Timestamp } from "@/components/ui/timestamp";
import type { EvaluationFailure } from "@/lib/api/control-detail";

export function ControlEvaluationFailureNote({
  failure,
  hasStates,
}: {
  failure: EvaluationFailure;
  // False when the control has never been evaluated successfully.
  hasStates: boolean;
}) {
  return (
    <p
      role="alert"
      className="text-xs text-destructive"
      data-testid="control-evaluation-failure"
    >
      The latest evaluation failed <Timestamp value={failure.failed_at} />.{" "}
      {failure.message}
      {hasStates
        ? " The state shown is the last one that could be evaluated."
        : null}
      {failure.reason === "timeout"
        ? " New evidence may not be evaluated until the next scheduled run or Evaluate now."
        : null}
    </p>
  );
}

export function RowEvaluationFailureNote({
  failure,
}: {
  failure: EvaluationFailure;
}) {
  return (
    <p
      className="mt-1 text-xs text-destructive"
      data-testid="controls-row-evaluation-failure"
      title={failure.message}
    >
      Evaluation failed <Timestamp value={failure.failed_at} />
    </p>
  );
}
