"use client";

// #3215, #3319 — asks how well a picked SCF anchor fits before anything is
// written: exact, or partial with a note saying what the anchor misses.
// Neither is preselected, so no fit is ever recorded that nobody stated. It
// only collects the answer; the caller sends it.
//
// AnchorFitFields is the question itself, for a list that asks it per row.
// AnchorFitQuestion wraps it in a form for one picked anchor, and takes focus
// when it opens: it can open out of view of the button that picked.

import { useEffect, useId, useRef, useState } from "react";

import { Button } from "@/components/ui/button";

export type AnchorFitAnswer =
  | { fit: "exact" }
  | { fit: "partial"; note: string };

/** What the person has entered so far; fit "" is unanswered. */
export type AnchorFitDraft = { fit: "" | "exact" | "partial"; note: string };

export const EMPTY_FIT_DRAFT: AnchorFitDraft = { fit: "", note: "" };

/** The answer a draft states, or null while it states none. */
export function fitAnswer(draft: AnchorFitDraft): AnchorFitAnswer | null {
  if (draft.fit === "exact") return { fit: "exact" };
  const note = draft.note.trim();
  return draft.fit === "partial" && note ? { fit: "partial", note } : null;
}

export function AnchorFitFields({
  legend,
  draft,
  onChange,
}: {
  legend: string;
  draft: AnchorFitDraft;
  onChange: (draft: AnchorFitDraft) => void;
}) {
  const id = useId();
  return (
    <>
      <fieldset className="space-y-1 text-sm">
        <legend className="font-medium">{legend}</legend>
        <label className="flex items-center gap-2">
          <input
            type="radio"
            name={`${id}-fit`}
            checked={draft.fit === "exact"}
            onChange={() => onChange({ ...draft, fit: "exact" })}
            data-testid="anchor-fit-exact"
          />
          Exact: the anchor covers the control
        </label>
        <label className="flex items-center gap-2">
          <input
            type="radio"
            name={`${id}-fit`}
            checked={draft.fit === "partial"}
            onChange={() => onChange({ ...draft, fit: "partial" })}
            data-testid="anchor-fit-partial"
          />
          Partial: the anchor misses something
        </label>
      </fieldset>
      {draft.fit === "partial" ? (
        <label className="block text-sm">
          What the anchor misses (required)
          <textarea
            className="mt-1 min-h-16 w-full rounded-md border bg-background p-2 text-sm"
            value={draft.note}
            onChange={(e) => onChange({ ...draft, note: e.target.value })}
            maxLength={2000}
            data-testid="anchor-fit-note"
          />
        </label>
      ) : null}
    </>
  );
}

export function AnchorFitQuestion({
  scfID,
  confirmLabel = `Map to ${scfID}`,
  focusKey,
  busy = false,
  onConfirm,
  onCancel,
  children,
}: {
  scfID: string;
  confirmLabel?: string;
  // Change it to move focus to the question again.
  focusKey?: number;
  busy?: boolean;
  onConfirm: (answer: AnchorFitAnswer) => void;
  onCancel: () => void;
  // What the person should read before confirming.
  children?: React.ReactNode;
}) {
  const [draft, setDraft] = useState<AnchorFitDraft>(EMPTY_FIT_DRAFT);
  const answer = fitAnswer(draft);
  const ref = useRef<HTMLFormElement>(null);
  useEffect(() => {
    ref.current?.focus();
  }, [focusKey]);

  return (
    <form
      ref={ref}
      tabIndex={-1}
      aria-label={`How well does ${scfID} fit?`}
      className="space-y-3 rounded-md border p-3"
      data-testid="anchor-fit-question"
      onSubmit={(e) => {
        e.preventDefault();
        if (answer) onConfirm(answer);
      }}
    >
      {children}
      <AnchorFitFields
        legend={`How well does ${scfID} fit?`}
        draft={draft}
        onChange={setDraft}
      />
      <div className="flex gap-2">
        <Button
          type="submit"
          size="sm"
          disabled={!answer || busy}
          data-testid="anchor-fit-confirm"
        >
          {confirmLabel}
        </Button>
        <Button type="button" size="sm" variant="ghost" onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  );
}
