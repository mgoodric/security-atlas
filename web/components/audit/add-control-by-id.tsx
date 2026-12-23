"use client";

import { useState } from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { controlLabel } from "@/lib/control-label";
import { resolveControlRef, type ControlRefMatch } from "@/lib/control-ref";

/** The control nav's "Add a control by id" form (#3344). */
export function AddControlById({ onAdd }: { onAdd: (id: string) => void }) {
  const [input, setInput] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [choice, setChoice] = useState<{
    matches: ControlRefMatch[];
    total: number;
  } | null>(null);
  const [busy, setBusy] = useState(false);

  function added(id: string) {
    onAdd(id);
    setInput("");
    setChoice(null);
  }

  async function submit() {
    const ref = input.trim();
    if (ref === "") return;
    setError(null);
    setChoice(null);
    setBusy(true);
    try {
      const found = await resolveControlRef(ref);
      if (found.kind === "one") added(found.id);
      else if (found.kind === "many") setChoice(found);
      else setError("No active control has that ID.");
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
      className="grid gap-1.5 border-t p-3"
    >
      <label className="text-xs text-muted-foreground" htmlFor="add-control-id">
        Add a control by id
      </label>
      <div className="flex gap-1.5">
        <Input
          id="add-control-id"
          type="text"
          value={input}
          onChange={(e) => {
            setInput(e.target.value);
            setError(null);
            setChoice(null);
          }}
          placeholder="control ID or UUID"
          data-testid="add-control-input"
          className="flex-1"
        />
        <Button
          type="submit"
          size="sm"
          variant="outline"
          disabled={busy}
          data-testid="add-control-submit"
        >
          Add
        </Button>
      </div>
      {error ? (
        <p
          role="alert"
          className="text-xs text-destructive"
          data-testid="add-control-error"
        >
          {error}
        </p>
      ) : null}
      {choice ? (
        <div className="grid gap-1" data-testid="add-control-choices">
          <p role="status" className="text-xs text-muted-foreground">
            {choice.total} controls have that ID. Choose one
            {choice.total > choice.matches.length
              ? `, or use a UUID (${choice.matches.length} shown)`
              : ""}
            :
          </p>
          {choice.matches.map((m) => (
            <Button
              key={m.id}
              type="button"
              size="sm"
              variant="ghost"
              className="h-auto justify-start text-left whitespace-normal"
              onClick={() => added(m.id)}
              data-testid="add-control-choice"
            >
              {controlLabel(m)} ({m.bundle_id})
            </Button>
          ))}
        </div>
      ) : null}
    </form>
  );
}
