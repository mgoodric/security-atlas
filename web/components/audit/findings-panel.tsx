// #3385 — findings against one control in an audit period: raise, rate and
// close. A finding is a shared top-level audit note with scope_type=finding
// and the control as its scope_id.

"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Person } from "@/components/ui/person";
import { Skeleton } from "@/components/ui/skeleton";
import { Timestamp } from "@/components/ui/timestamp";
import {
  createNote,
  getNoteThread,
  recordFindingEvent,
  type AuditNote,
  type FindingSeverity,
} from "@/lib/api/audit";
import { canRate, isFinding, isLowering, SEVERITIES } from "./findings-model";

const SELECT_CLASS =
  "h-8 rounded-lg border border-input bg-transparent px-2 text-sm outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50";

export function FindingsPanel({
  auditPeriodId,
  controlId,
}: {
  auditPeriodId: string;
  controlId: string;
}) {
  const queryClient = useQueryClient();
  const [body, setBody] = useState("");
  const key = ["audit", "notes", auditPeriodId, "finding", controlId];
  const refresh = () => queryClient.invalidateQueries({ queryKey: key });

  const thread = useQuery({
    queryKey: key,
    queryFn: () =>
      getNoteThread({
        audit_period_id: auditPeriodId,
        scope_type: "finding",
        scope_id: controlId,
      }),
  });
  const create = useMutation({
    mutationFn: () =>
      createNote({
        audit_period_id: auditPeriodId,
        scope_type: "finding",
        scope_id: controlId,
        body,
        visibility: "shared",
      }),
    onSuccess: () => {
      setBody("");
      refresh();
    },
  });
  const findings = (thread.data ?? []).filter(isFinding);

  return (
    <div data-testid="findings-panel" className="grid gap-3">
      {thread.isLoading ? <Skeleton className="h-12 w-full" /> : null}
      {thread.error ? (
        <Alert variant="destructive">
          <AlertDescription>{(thread.error as Error).message}</AlertDescription>
        </Alert>
      ) : null}
      {thread.isSuccess && findings.length === 0 ? (
        <p
          data-testid="findings-empty"
          className="text-sm text-muted-foreground"
        >
          No findings on this control in this period.
        </p>
      ) : null}
      {findings.length > 0 ? (
        <ul className="grid gap-2">
          {findings.map((note) => (
            <FindingItem key={note.id} note={note} onSettled={refresh} />
          ))}
        </ul>
      ) : null}

      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (body.trim() !== "") create.mutate();
        }}
        className="grid gap-2"
      >
        <textarea
          value={body}
          onChange={(e) => setBody(e.target.value)}
          data-testid="finding-body"
          aria-label="New finding"
          placeholder="Describe a new finding…"
          rows={3}
          className="w-full rounded-lg border border-input bg-transparent px-2.5 py-1.5 text-sm outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50"
        />
        <Button
          type="submit"
          size="sm"
          className="justify-self-start"
          disabled={create.isPending || body.trim() === ""}
          data-testid="finding-submit"
        >
          {create.isPending ? "Raising…" : "Raise finding"}
        </Button>
        {create.error ? (
          <Alert variant="destructive">
            <AlertDescription>{create.error.message}</AlertDescription>
          </Alert>
        ) : null}
      </form>
    </div>
  );
}

function FindingItem({
  note,
  onSettled,
}: {
  note: AuditNote;
  onSettled: () => void;
}) {
  const state = note.finding;
  const [severity, setSeverity] = useState<FindingSeverity | "">("");
  const [reason, setReason] = useState("");
  const [confirming, setConfirming] = useState(false);
  const record = useMutation({
    mutationFn: (event: Parameters<typeof recordFindingEvent>[1]) =>
      recordFindingEvent(note.id, event),
    onSuccess: () => {
      setSeverity("");
      setReason("");
    },
    // A refusal may mean someone else got there first, so reload either way.
    onSettled: () => {
      setConfirming(false);
      onSettled();
    },
  });
  const why = reason.trim();
  const needsReason =
    severity !== "" && isLowering(state?.severity, severity) && why === "";

  return (
    <li
      data-testid="finding-item"
      className="grid gap-2 rounded-md border p-2.5 text-sm"
    >
      {state ? (
        <div className="flex flex-wrap items-center gap-2">
          <Badge variant="outline" data-testid="finding-severity">
            {state.severity ?? "No severity"}
          </Badge>
          <Badge variant="secondary" data-testid="finding-status">
            {state.closed_at ? "Closed" : "Open"}
          </Badge>
          <span className="text-xs text-muted-foreground tabular-nums">
            raised <Timestamp value={note.created_at} style="datetime" />
          </span>
        </div>
      ) : null}
      <p className="whitespace-pre-wrap">{note.body}</p>

      {state && state.history.length > 0 ? (
        <ul
          data-testid="finding-history"
          className="grid gap-0.5 text-xs text-muted-foreground"
        >
          {state.history.map((e, i) => (
            <li key={i}>
              {e.kind === "closed" ? "Closed" : `Rated ${e.severity}`} by{" "}
              <Person id={e.actor} />{" "}
              <Timestamp value={e.created_at} style="datetime" />
              {e.reason ? `: ${e.reason}` : ""}
            </li>
          ))}
        </ul>
      ) : null}

      {state?.can_record && canRate(state) ? (
        <div className="flex flex-wrap items-center gap-2">
          <select
            aria-label="Severity"
            data-testid="finding-severity-select"
            value={severity}
            onChange={(e) =>
              setSeverity(e.target.value as FindingSeverity | "")
            }
            className={SELECT_CLASS}
          >
            <option value="">Severity…</option>
            {SEVERITIES.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
          <Input
            value={reason}
            onChange={(e) => {
              setReason(e.target.value);
              setConfirming(false);
            }}
            maxLength={500}
            aria-label="Reason"
            placeholder={
              state.closed_at
                ? "Reason (optional)"
                : "Reason (to lower or close)"
            }
            data-testid="finding-reason"
            className="min-w-48 flex-1"
          />
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={record.isPending || severity === "" || needsReason}
            onClick={() => {
              if (severity !== "") {
                record.mutate({ kind: "severity", severity, reason: why });
              }
            }}
            data-testid="finding-rate"
          >
            Set severity
          </Button>
          {state.closed_at ? null : (
            <Button
              type="button"
              size="sm"
              variant={confirming ? "destructive" : "outline"}
              disabled={record.isPending || why === ""}
              onClick={() => {
                if (confirming) {
                  record.mutate({ kind: "closed", reason: why });
                } else {
                  setConfirming(true);
                }
              }}
              data-testid="finding-close"
            >
              {confirming ? "Confirm close (no reopen)" : "Close finding"}
            </Button>
          )}
        </div>
      ) : null}
      {record.error ? (
        <Alert variant="destructive" data-testid="finding-error">
          <AlertDescription>{record.error.message}</AlertDescription>
        </Alert>
      ) : null}
    </li>
  );
}
