"use client";

// #3319 — approve several clear rows of a control import in one action. Each
// row shows its top candidate and asks how well it fits, with nothing
// preselected and no control that answers them all. Only answered rows are
// sent; the rest stay pending.

import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";

import {
  AnchorFitFields,
  type AnchorFitDraft,
  EMPTY_FIT_DRAFT,
  fitAnswer,
} from "@/components/control/anchor-fit-question";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { bffControlFetch } from "@/lib/api/_shared";
import {
  batchPath,
  type ApproveClearResult,
  type ClearAnswer,
  fitLabel,
  isClearRow,
  MAX_CLEAR_ANSWERS,
  type RowList,
  rowsQuery,
  SUGGESTIONS_POLL_MS,
  topCandidates,
} from "@/lib/api/control-imports";

export function ClearRowsPanel({
  batchID,
  busy,
  skipped,
  onSubmit,
  onCancel,
}: {
  batchID: string;
  busy: boolean;
  // The rows the last submit left unapproved, with the platform's reason.
  skipped: NonNullable<ApproveClearResult["skipped"]>;
  onSubmit: (answers: ClearAnswer[]) => void;
  onCancel: () => void;
}) {
  // Every pending row, whatever the page is filtered to.
  const filter = { status: "pending", noCandidateReaches: false } as const;
  const rowsQ = useQuery({
    queryKey: ["control-import", batchID, "rows", filter],
    queryFn: () =>
      bffControlFetch<RowList>(
        `${batchPath(batchID)}/rows${rowsQuery(filter)}`,
      ),
    refetchInterval: (q) =>
      q.state.data?.suggestions_status === "pending"
        ? SUGGESTIONS_POLL_MS
        : false,
  });
  const preparing = rowsQ.data?.suggestions_status === "pending";
  // Keyed by row and anchor, so an answer never moves to a candidate that
  // replaced the one it was given about.
  const [drafts, setDrafts] = useState<Record<string, AnchorFitDraft>>({});
  const ref = useRef<HTMLFormElement>(null);
  useEffect(() => {
    ref.current?.focus();
  }, []);

  const rows = (rowsQ.data?.rows ?? []).filter(isClearRow).map((row) => {
    const top = topCandidates(row, 1)[0];
    const key = `${row.id} ${top.scf_id}`;
    return { row, top, key, draft: drafts[key] ?? EMPTY_FIT_DRAFT };
  });
  const answers: ClearAnswer[] = [];
  let unfinished = 0;
  for (const { row, top, draft } of rows) {
    const answer = fitAnswer(draft);
    if (answer) {
      answers.push({
        row_id: row.id,
        scf_id: top.scf_id,
        anchor_fit: answer.fit,
        ...(answer.fit === "partial" ? { anchor_fit_note: answer.note } : {}),
      });
    } else if (draft.fit !== "") {
      unfinished++;
    }
  }

  return (
    <form
      ref={ref}
      tabIndex={-1}
      aria-label="Approve clear rows"
      className="space-y-3 rounded-lg border p-4"
      data-testid="control-import-clear-panel"
      onSubmit={(e) => {
        e.preventDefault();
        if (
          answers.length > 0 &&
          answers.length <= MAX_CLEAR_ANSWERS &&
          unfinished === 0
        ) {
          onSubmit(answers);
        }
      }}
    >
      <p className="text-sm">
        These pending rows have a top candidate from the crosswalk that reaches
        all of their tested criteria. Say how well each one fits. Each answered
        row becomes a control in your organisation; the others stay pending.
      </p>
      {rowsQ.isLoading ? (
        <Skeleton className="h-24 w-full" />
      ) : rowsQ.isError ? (
        <Alert variant="destructive">
          <AlertDescription>{rowsQ.error.message}</AlertDescription>
        </Alert>
      ) : rows.length === 0 ? (
        <p
          className="text-sm text-muted-foreground"
          data-testid="control-import-clear-empty"
        >
          {preparing
            ? "Suggestions are still being prepared."
            : "No pending row is clear. Approve rows one at a time."}
        </p>
      ) : (
        <ul className="max-h-[32rem] space-y-2 overflow-y-auto">
          {rows.map(({ row, top, key, draft }) => (
            <li
              key={key}
              className="space-y-2 rounded-md border p-3"
              data-testid="control-import-clear-row"
              data-external-id={row.external_id}
            >
              <div className="text-sm">
                <p>
                  <span className="font-mono">{row.external_id}</span>{" "}
                  {row.title}
                </p>
                {row.description ? (
                  <p className="text-muted-foreground">{row.description}</p>
                ) : null}
                <p className="mt-1">
                  <span className="font-mono">{top.scf_id}</span> {top.title}
                </p>
                <p className="text-xs text-muted-foreground">{fitLabel(top)}</p>
              </div>
              <AnchorFitFields
                legend={`How well does ${top.scf_id} fit ${row.external_id}?`}
                draft={draft}
                onChange={(d) => setDrafts((all) => ({ ...all, [key]: d }))}
              />
              {draft.fit !== "" ? (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() =>
                    setDrafts((all) => ({ ...all, [key]: EMPTY_FIT_DRAFT }))
                  }
                  data-testid="control-import-clear-unanswer"
                >
                  Leave pending
                </Button>
              ) : null}
            </li>
          ))}
        </ul>
      )}
      {skipped.length > 0 ? (
        <Alert variant="destructive" data-testid="control-import-clear-skipped">
          <AlertDescription>
            <p>Not approved:</p>
            <ul>
              {skipped.map((s) => (
                <li key={`${s.row_number} ${s.external_id}`}>
                  {s.external_id || `Row ${s.row_number}`}: {s.reason}
                </li>
              ))}
            </ul>
          </AlertDescription>
        </Alert>
      ) : null}
      <div className="flex flex-wrap items-center gap-2">
        <Button
          type="submit"
          size="sm"
          disabled={
            busy ||
            answers.length === 0 ||
            answers.length > MAX_CLEAR_ANSWERS ||
            unfinished > 0
          }
          data-testid="control-import-clear-submit"
        >
          Approve {answers.length} answered{" "}
          {answers.length === 1 ? "row" : "rows"}
        </Button>
        <Button type="button" size="sm" variant="ghost" onClick={onCancel}>
          Cancel
        </Button>
        {answers.length > MAX_CLEAR_ANSWERS ? (
          <span className="text-xs text-muted-foreground">
            At most {MAX_CLEAR_ANSWERS} rows at once. Leave some pending.
          </span>
        ) : null}
        {unfinished > 0 ? (
          <span className="text-xs text-muted-foreground">
            A partial fit needs what the anchor misses.
          </span>
        ) : null}
      </div>
    </form>
  );
}
