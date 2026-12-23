"use client";

// #3215 — asks how well a picked SCF anchor fits before anything is written:
// exact, or partial with a note saying what the anchor misses. Neither is
// preselected, so no fit is ever recorded that nobody stated. It only collects
// the answer; the caller sends it.

import { useId, useState } from "react";

import { Button } from "@/components/ui/button";

export type AnchorFitAnswer =
  | { fit: "exact" }
  | { fit: "partial"; note: string };

export function AnchorFitQuestion({
  scfID,
  busy = false,
  onConfirm,
  onCancel,
  children,
}: {
  scfID: string;
  busy?: boolean;
  onConfirm: (answer: AnchorFitAnswer) => void;
  onCancel: () => void;
  // What the person should read before confirming.
  children?: React.ReactNode;
}) {
  const id = useId();
  const [fit, setFit] = useState<"" | "exact" | "partial">("");
  const [note, setNote] = useState("");
  const ready = fit === "exact" || (fit === "partial" && note.trim() !== "");

  return (
    <form
      className="space-y-3 rounded-md border p-3"
      data-testid="anchor-fit-question"
      onSubmit={(e) => {
        e.preventDefault();
        if (fit === "exact") onConfirm({ fit });
        else if (fit === "partial" && note.trim()) {
          onConfirm({ fit, note: note.trim() });
        }
      }}
    >
      {children}
      <fieldset className="space-y-1 text-sm">
        <legend className="font-medium">How well does {scfID} fit?</legend>
        <label className="flex items-center gap-2">
          <input
            type="radio"
            name={`${id}-fit`}
            checked={fit === "exact"}
            onChange={() => setFit("exact")}
            data-testid="anchor-fit-exact"
          />
          Exact: the anchor covers the control
        </label>
        <label className="flex items-center gap-2">
          <input
            type="radio"
            name={`${id}-fit`}
            checked={fit === "partial"}
            onChange={() => setFit("partial")}
            data-testid="anchor-fit-partial"
          />
          Partial: the anchor misses something
        </label>
      </fieldset>
      {fit === "partial" ? (
        <label className="block text-sm">
          What the anchor misses (required)
          <textarea
            className="mt-1 min-h-16 w-full rounded-md border bg-background p-2 text-sm"
            value={note}
            onChange={(e) => setNote(e.target.value)}
            maxLength={2000}
            data-testid="anchor-fit-note"
          />
        </label>
      ) : null}
      <div className="flex gap-2">
        <Button
          type="submit"
          size="sm"
          disabled={!ready || busy}
          data-testid="anchor-fit-confirm"
        >
          Map to {scfID}
        </Button>
        <Button type="button" size="sm" variant="ghost" onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  );
}
