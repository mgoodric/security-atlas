"use client";

// #3349 — carry mappings from an earlier version of your own framework onto
// the current one. Everything that would be added is listed first and
// nothing is written until the person confirms. Mappings of requirements
// with the same text are ticked; where the text changed they are not.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import {
  carryMappings,
  type CarriedRequirement,
  type CarryPlan,
  fetchCarryOver,
  type OverlayEdge,
} from "@/lib/api/framework-mapping";

export function CarryOver({ versionId }: { versionId: string }) {
  const qc = useQueryClient();
  const [carried, setCarried] = useState<number | null>(null);
  const q = useQuery({
    queryKey: ["framework-version", versionId, "carry-over"],
    queryFn: () => fetchCarryOver(versionId),
    retry: false,
  });
  const plan = q.data?.carry_over;
  if (q.error) {
    // Only an admin or GRC engineer may carry mappings over.
    if ((q.error as { status?: number }).status === 403) return null;
    return (
      <Alert variant="destructive">
        <AlertDescription>{q.error.message}</AlertDescription>
      </Alert>
    );
  }
  if (!plan) return null;
  const open =
    plan.unchanged.length + plan.changed.flatMap((r) => r.mappings).length;
  if (open === 0 && plan.changed.length === 0 && plan.gone.length === 0) {
    return carried === null ? null : <Done count={carried} />;
  }
  return (
    <>
      {carried === null ? null : <Done count={carried} />}
      <CarryCard
        // A different answer starts from the default ticks again.
        key={plan.digest}
        plan={plan}
        onCarried={(count) => {
          setCarried(count);
          void qc.invalidateQueries({
            queryKey: ["framework-version", versionId],
          });
        }}
        onRefused={() => void q.refetch()}
      />
    </>
  );
}

function Done({ count }: { count: number }) {
  return (
    <p role="status" className="text-sm" data-testid="carry-over-done">
      {count} mappings carried over.
    </p>
  );
}

function CarryCard({
  plan,
  onCarried,
  onRefused,
}: {
  plan: CarryPlan;
  onCarried: (count: number) => void;
  onRefused: () => void;
}) {
  const [picked, setPicked] = useState<Set<string>>(
    () => new Set(plan.unchanged.map((m) => m.id)),
  );
  const carry = useMutation({
    mutationFn: () =>
      carryMappings({
        from: plan.from,
        to: plan.to,
        digest: plan.digest,
        mapping_ids: [...picked],
      }),
    onSuccess: (out) => onCarried(out.created.length),
    onError: onRefused,
  });
  const toggle = (id: string, on: boolean) => {
    const next = new Set(picked);
    if (on) next.add(id);
    else next.delete(id);
    setPicked(next);
  };
  const choice = (m: OverlayEdge) => (
    <li key={m.id} data-testid="carry-over-mapping">
      <label className="flex items-start gap-2">
        <Checkbox
          checked={picked.has(m.id)}
          onCheckedChange={(v) => toggle(m.id, v === true)}
        />
        <span>
          <Mapping m={m} />
        </span>
      </label>
    </li>
  );
  return (
    <Card data-testid="carry-over">
      <CardHeader>
        <CardTitle>Carry over mappings from {plan.from_version}</CardTitle>
        <CardDescription>
          Nothing is added until you confirm. The mappings on{" "}
          {plan.from_version} stay as they are.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-4 text-sm">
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
            <h3 className="font-medium">
              Text changed ({plan.changed.length})
            </h3>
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
                    <p className="text-muted-foreground">
                      No mapping to carry.
                    </p>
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
              {plan.gone.map((r: CarriedRequirement) => (
                <li key={r.code}>
                  <span className="font-mono text-xs">{r.code}</span> {r.title}
                  {r.mappings.length > 0 ? (
                    <ul className="ml-4 text-muted-foreground">
                      {r.mappings.map((m) => (
                        <li key={m.id}>
                          <Mapping m={m} />
                        </li>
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
            {plan.already_mapped.length} mappings are already on{" "}
            {plan.to_version}.
          </p>
        ) : null}
        {carry.error ? (
          <Alert variant="destructive">
            <AlertDescription>{carry.error.message}</AlertDescription>
          </Alert>
        ) : null}
        <Button
          size="sm"
          disabled={picked.size === 0 || carry.isPending}
          onClick={() => carry.mutate()}
        >
          Carry over {picked.size} mappings
        </Button>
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
