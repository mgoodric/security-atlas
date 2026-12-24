"use client";

// #3329 — the mappings a new SCF release left behind, with their approval:
// the organisation's own mappings, and (super-admins only) the crosswalk
// edges. The platform keeps the role and people-only checks; a section whose
// read it refuses (403) is not shown.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { APIError } from "@/lib/api/base";
import {
  approveEdgeRemap,
  approveOverlayRemap,
  bulkApproveUnchangedEdges,
  fetchEdgeRemapProposals,
  fetchOverlayRemapProposals,
  lookupAnchors,
  type OverlayRemapProposal,
} from "@/lib/api/remap";
import {
  REMAP_CLASS_LABELS,
  isPending,
  needsExplicitAnchor,
} from "@/lib/remap-review";

type Proposal = Pick<
  OverlayRemapProposal,
  | "id"
  | "framework"
  | "framework_version"
  | "requirement_code"
  | "relationship_type"
  | "legacy_scf_id"
  | "legacy_release"
  | "target_release"
  | "class"
  | "successor_scf_ids"
> & { status: string };

export function MappingRemaps() {
  const qc = useQueryClient();
  const overlaysQ = useQuery({
    queryKey: ["remap-proposals", "overlays"],
    queryFn: fetchOverlayRemapProposals,
    retry: false,
  });
  // The same key as the page's edge read, so it is fetched once.
  const edgesQ = useQuery({
    queryKey: ["remap-proposals", "edges"],
    queryFn: fetchEdgeRemapProposals,
    retry: false,
  });
  const bulk = useMutation({
    mutationFn: bulkApproveUnchangedEdges,
    onSettled: () => qc.invalidateQueries({ queryKey: ["remap-proposals"] }),
  });

  const overlays = (overlaysQ.data?.proposals ?? []).filter(isPending);
  const edges = (edgesQ.data?.proposals ?? [])
    .filter(isPending)
    .map((e) => ({ ...e, framework: e.framework_slug }));
  const unchanged = edges.filter(
    (e) => e.class === "unchanged" && e.status === "open",
  ).length;
  const overlaysFailed =
    overlaysQ.isError &&
    !(overlaysQ.error instanceof APIError && overlaysQ.error.status === 403);

  return (
    <>
      {overlaysFailed ? (
        <Alert variant="destructive" data-testid="overlay-remaps-error">
          <AlertDescription>
            Could not load your mapping proposals:{" "}
            {(overlaysQ.error as Error).message}
          </AlertDescription>
        </Alert>
      ) : null}
      {overlays.length > 0 ? (
        <section className="space-y-2" data-testid="overlay-remaps">
          <h2 className="text-base font-semibold">
            Your organisation&apos;s mappings ({overlays.length})
          </h2>
          {overlays.map((p) => (
            <RemapRow key={p.id} proposal={p} approve={approveOverlayRemap} />
          ))}
        </section>
      ) : null}
      {edges.length > 0 || bulk.data || bulk.error ? (
        <section className="space-y-2" data-testid="edge-remaps">
          <h2 className="text-base font-semibold">
            Crosswalk edges ({edges.length})
          </h2>
          {unchanged > 0 ? (
            <Button
              data-testid="edge-remap-bulk-approve"
              disabled={bulk.isPending}
              onClick={() => bulk.mutate()}
            >
              Approve all unchanged edges ({unchanged})
            </Button>
          ) : null}
          {bulk.error ? (
            <p role="alert" className="text-sm text-destructive">
              {bulk.error.message}
            </p>
          ) : null}
          {bulk.data && bulk.data.skipped.length > 0 ? (
            <Alert data-testid="edge-remap-bulk-skipped">
              <AlertDescription>
                {bulk.data.skipped.length} left open:{" "}
                {bulk.data.skipped.map((s) => s.reason).join("; ")}
              </AlertDescription>
            </Alert>
          ) : null}
          {edges.map((p) => (
            <RemapRow key={p.id} proposal={p} approve={approveEdgeRemap} />
          ))}
        </section>
      ) : null}
    </>
  );
}

function RemapRow({
  proposal: p,
  approve,
}: {
  proposal: Proposal;
  approve: (id: string, body: { scf_id?: string }) => Promise<unknown>;
}) {
  const qc = useQueryClient();
  const listId = useId();
  const [chosen, setChosen] = useState("");
  // As for controls: split, reused and successor-less are never defaulted.
  const explicit =
    needsExplicitAnchor(p.class) || p.successor_scf_ids.length !== 1;
  const code = explicit ? chosen.trim() : p.successor_scf_ids[0];

  const legacyQ = useQuery({
    queryKey: ["scf-anchors", p.legacy_release, [p.legacy_scf_id]],
    queryFn: () => lookupAnchors(p.legacy_release, [p.legacy_scf_id]),
    staleTime: Infinity,
  });
  const targets = p.successor_scf_ids.slice(0, 10);
  const targetQ = useQuery({
    queryKey: ["scf-anchors", p.target_release, targets],
    queryFn: () => lookupAnchors(p.target_release, targets),
    enabled: targets.length > 0,
    staleTime: Infinity,
  });
  const decide = useMutation({
    mutationFn: () => approve(p.id, explicit ? { scf_id: code } : {}),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["remap-proposals"] }),
  });

  const named = (release: string, c: string, name?: string) =>
    `${c}@${release}${name ? ` ${name}` : ""}`;
  const what = `${p.framework}:${p.framework_version} ${p.requirement_code}`;

  return (
    <Card data-testid="mapping-remap" data-proposal-id={p.id}>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2 text-sm">
          <span className="font-mono">{what}</span>
          <span className="text-muted-foreground">{p.relationship_type}</span>
          <Badge variant={p.class === "reused_id" ? "warning" : "outline"}>
            {REMAP_CLASS_LABELS[p.class]}
          </Badge>
          {p.status === "rejected" ? (
            <Badge variant="secondary">Rejected earlier</Badge>
          ) : null}
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-2 text-sm">
        <p>
          Now:{" "}
          {named(
            p.legacy_release,
            p.legacy_scf_id,
            legacyQ.data?.anchors[p.legacy_scf_id]?.name,
          )}
        </p>
        <p>
          Proposed:{" "}
          {targets.length === 0
            ? "no successor"
            : targets
                .map((c) =>
                  named(p.target_release, c, targetQ.data?.anchors[c]?.name),
                )
                .join("; ")}
        </p>
        {explicit ? (
          <>
            <Input
              list={listId}
              className="max-w-xs"
              aria-label={`Anchor code in ${p.target_release} for ${what}`}
              placeholder={`Anchor code in ${p.target_release}`}
              value={chosen}
              onChange={(e) => setChosen(e.target.value)}
            />
            <datalist id={listId}>
              {targets.map((c) => (
                <option key={c} value={c} />
              ))}
            </datalist>
          </>
        ) : null}
        {decide.error ? (
          <p role="alert" className="text-destructive">
            {decide.error.message}
          </p>
        ) : null}
        <Button
          size="sm"
          data-testid="mapping-remap-approve"
          aria-label={`Approve ${what}`}
          disabled={!code || decide.isPending}
          onClick={() => decide.mutate()}
        >
          Approve
        </Button>
      </CardContent>
    </Card>
  );
}
