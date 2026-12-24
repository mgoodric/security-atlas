"use client";

// #3349 — carry mappings from an earlier version of your own framework onto
// the current one. Everything that would be added is listed first and
// nothing is written until the person confirms. Ticked to start with: the
// mappings of requirements with the same text, on the current SCF release.

import {
  keepPreviousData,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useId, useRef, useState } from "react";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Select } from "@/components/ui/select";
import {
  carryMappings,
  type CarryPlan,
  fetchCarryOver,
  type OverlayEdge,
} from "@/lib/api/framework-mapping";
import {
  carryable,
  chosen,
  defaultTicks,
  olderRelease,
} from "@/lib/carry-over";

export function CarryOver({
  versionId,
  release,
}: {
  versionId: string;
  release: string | null;
}) {
  const qc = useQueryClient();
  const ids = useId();
  const status = useRef<HTMLDivElement>(null);
  const [from, setFrom] = useState("");
  const q = useQuery({
    queryKey: ["framework-version", versionId, "carry-over", from],
    queryFn: () => fetchCarryOver(versionId, from),
    placeholderData: keepPreviousData,
    retry: false,
  });
  // Held here, so that a refusal outlives the list being read again.
  const carry = useMutation({
    mutationFn: carryMappings,
    onSuccess: () => {
      void qc.invalidateQueries({
        queryKey: ["framework-version", versionId],
      });
      // The button may be gone with the list.
      status.current?.focus();
    },
    onError: () => void q.refetch(),
  });
  // Only an admin or GRC engineer may carry mappings over.
  if ((q.error as { status?: number } | null)?.status === 403) return null;

  const plan = q.data?.carry_over;
  const message = q.isLoading
    ? "Checking for mappings to carry over…"
    : carry.data
      ? `${carry.data.created.length} mappings carried over.`
      : "";
  return (
    <>
      {/* Mounted before its text, so that it is announced. */}
      <div
        ref={status}
        role="status"
        tabIndex={-1}
        className={message ? "text-sm" : "sr-only"}
        data-testid="carry-over-status"
      >
        {message}
      </div>
      {carry.error ? (
        <Alert variant="destructive">
          <AlertDescription>{carry.error.message}</AlertDescription>
        </Alert>
      ) : null}
      {q.error ? (
        <Alert variant="destructive">
          <AlertDescription>{q.error.message}</AlertDescription>
        </Alert>
      ) : null}
      {plan && plan.sources.length > 1 ? (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <label htmlFor={`${ids}-from`}>Carry mappings from</label>
          <Select
            id={`${ids}-from`}
            value={plan.from}
            onChange={(e) => {
              carry.reset();
              setFrom(e.target.value);
            }}
          >
            {plan.sources.map((s) => (
              <option key={s.id} value={s.id}>
                {s.version} ({s.mappings} mappings)
              </option>
            ))}
          </Select>
        </div>
      ) : null}
      {plan ? (
        <Plan
          // Another source starts from the default ticks; the same source
          // read again keeps the person's.
          key={plan.from}
          plan={plan}
          release={release}
          busy={carry.isPending || q.isPlaceholderData}
          onCarry={(mappingIds) =>
            carry.mutate({
              from: plan.from,
              to: plan.to,
              digest: plan.digest,
              mapping_ids: mappingIds,
            })
          }
        />
      ) : null}
    </>
  );
}

function Plan({
  plan,
  release,
  busy,
  onCarry,
}: {
  plan: CarryPlan;
  release: string | null;
  busy: boolean;
  onCarry: (mappingIds: string[]) => void;
}) {
  const [seen] = useState(() => new Set(carryable(plan).map((m) => m.id)));
  const [picked, setPicked] = useState(() => defaultTicks(plan, release));
  const open = carryable(plan).length;
  if (open === 0 && plan.changed.length === 0 && plan.gone.length === 0) {
    return null;
  }
  const selected = chosen(plan, picked);
  const toggle = (id: string, on: boolean) => {
    const next = new Set(picked);
    if (on) next.add(id);
    else next.delete(id);
    setPicked(next);
  };
  const mapping = (m: OverlayEdge) => (
    <>
      <Mapping m={m} />
      {olderRelease(m, release) ? (
        <Badge variant="warning" className="ml-1">
          Older SCF release: will not count until remapped
        </Badge>
      ) : null}
    </>
  );
  const choice = (m: OverlayEdge) => (
    <li key={m.id} data-testid="carry-over-mapping">
      <label className="flex items-start gap-2">
        <Checkbox
          checked={picked.has(m.id)}
          onCheckedChange={(v) => toggle(m.id, v === true)}
        />
        <span className="min-w-0 [overflow-wrap:anywhere]">
          {mapping(m)}
          {seen.has(m.id) ? null : (
            <Badge variant="outline" className="ml-1">
              New since you looked
            </Badge>
          )}
        </span>
      </label>
    </li>
  );
  const lists = (
    <div className="space-y-4 [overflow-wrap:anywhere]">
      {plan.unchanged.length > 0 ? (
        <section data-testid="carry-over-unchanged">
          <h3 className="font-medium">
            Same code and text ({plan.unchanged.length})
          </h3>
          <ul className="space-y-1">{plan.unchanged.map(choice)}</ul>
        </section>
      ) : null}
      {plan.changed.length > 0 ? (
        <section data-testid="carry-over-changed">
          <h3 className="font-medium">Text changed ({plan.changed.length})</h3>
          <p className="text-muted-foreground">
            Not ticked: check that each mapping still fits the new text.
          </p>
          <ul className="space-y-2">
            {plan.changed.map((r) => (
              <li key={r.code}>
                <Text label="Was" code={r.code} r={r} />
                <Text
                  label="Now"
                  code={r.code}
                  r={{
                    title: r.new_title ?? "",
                    description: r.new_description ?? "",
                  }}
                />
                {r.mappings.length === 0 ? (
                  <p className="text-muted-foreground">No mapping to carry.</p>
                ) : (
                  <ul className="space-y-1">{r.mappings.map(choice)}</ul>
                )}
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {plan.gone.length > 0 ? (
        <section data-testid="carry-over-gone">
          <h3 className="font-medium">
            Not in {plan.to_version} ({plan.gone.length})
          </h3>
          <ul className="space-y-1">
            {plan.gone.map((r) => (
              <li key={r.code}>
                <span className="font-mono text-xs">{r.code}</span> {r.title}
                {r.mappings.length > 0 ? (
                  <ul className="ml-4 text-muted-foreground">
                    {r.mappings.map((m) => (
                      <li key={m.id}>{mapping(m)}</li>
                    ))}
                  </ul>
                ) : null}
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {plan.already_mapped.length > 0 ? (
        <p className="text-muted-foreground">
          {plan.already_mapped.length} mappings are already on {plan.to_version}
          .
        </p>
      ) : null}
    </div>
  );
  return (
    <Card data-testid="carry-over">
      <CardHeader>
        <CardTitle>Carry over mappings from {plan.from_version}</CardTitle>
        <CardDescription>
          {open > 0
            ? `Nothing is added until you confirm. The mappings on ${plan.from_version} stay as they are.`
            : "No mapping can be carried over."}
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-4 text-sm">
        {open > 0 ? (
          <>
            {lists}
            <Button
              size="sm"
              disabled={selected.length === 0 || busy}
              onClick={() => onCarry(selected)}
            >
              Carry over {selected.length} mappings
            </Button>
          </>
        ) : (
          <details>
            <summary className="cursor-pointer">
              {plan.changed.length} requirements changed, {plan.gone.length}{" "}
              removed
            </summary>
            <div className="mt-2">{lists}</div>
          </details>
        )}
      </CardContent>
    </Card>
  );
}

function Mapping({ m }: { m: OverlayEdge }) {
  return (
    <>
      <span className="font-mono text-xs">{m.requirement_code}</span> to{" "}
      <span className="font-mono text-xs">{m.anchor_code}</span> (SCF{" "}
      {m.scf_release}), {m.relationship_type}, strength {m.strength}:{" "}
      {m.rationale}{" "}
      <span className="text-muted-foreground">Source: {m.source_ref}</span>
    </>
  );
}

function Text({
  label,
  code,
  r,
}: {
  label: string;
  code: string;
  r: { title: string; description: string };
}) {
  return (
    <p>
      {label}: <span className="font-mono text-xs">{code}</span> {r.title}
      {r.description ? (
        <span className="text-muted-foreground"> {r.description}</span>
      ) : null}
    </p>
  );
}
