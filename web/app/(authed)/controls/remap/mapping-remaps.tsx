"use client";

// #3329 — the mappings a new SCF release left behind, with their approval:
// the organisation's own mappings, and (super-admins only) the crosswalk
// edges. The platform keeps the role and people-only checks; a section whose
// read it refuses (403) is not shown.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";

import { AnchorSearch } from "@/components/mappings/anchor-search";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPortal,
  DialogTitle,
} from "@/components/ui/dialog";
import { APIError } from "@/lib/api/base";
import { getMe } from "@/lib/api/me";
import {
  BULK_APPROVE_LIMIT,
  approveEdgeRemap,
  approveOverlayRemap,
  bulkApproveUnchangedEdges,
  fetchEdgeRemapProposals,
  fetchOverlayRemapProposals,
  lookupAnchors,
  type OverlayRemapProposal,
  type ShownEdge,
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
> & {
  status: string;
  /** Crosswalk edges carry it, and their approval restates it. */
  content_digest?: string;
  /** Crosswalk edges carry it; an own mapping's is looked up. */
  legacy_anchor_title?: string;
};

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
  // The platform admits admin and grc_engineer to these approvals.
  const meQ = useQuery({ queryKey: ["me"], queryFn: getMe });
  const canApprove = Boolean(meQ.data?.is_approver);
  // What the reviewer confirms, taken when the dialog opens so a refetch
  // cannot change it; null while no dialog is open. The names are for the
  // answer: a skipped edge is often gone from the list by then.
  const [confirming, setConfirming] = useState<{
    edges: ShownEdge[];
    names: Map<string, string>;
    of: number;
  } | null>(null);
  // Edges skipped on this visit stay out of the next batch, so rows that are
  // always skipped cannot hold back the ones after the limit.
  const [leftOut, setLeftOut] = useState<ReadonlySet<string>>(new Set());
  const bulk = useMutation({
    mutationFn: (sent: { edges: ShownEdge[]; names: Map<string, string> }) =>
      bulkApproveUnchangedEdges(sent.edges),
    onSuccess: (r) =>
      setLeftOut(
        (prev) => new Set([...prev, ...r.skipped.map((s) => s.proposal_id)]),
      ),
    onSettled: () => qc.invalidateQueries({ queryKey: ["remap-proposals"] }),
  });

  const overlays = (overlaysQ.data?.proposals ?? []).filter(isPending);
  const edges = (edgesQ.data?.proposals ?? [])
    .filter(isPending)
    .map((e) => ({ ...e, framework: e.framework_slug }));
  const unchanged = edges.filter(
    (e) => e.class === "unchanged" && e.status === "open",
  );
  const offered = unchanged.filter((e) => !leftOut.has(e.id));
  const sending = offered.slice(0, BULK_APPROVE_LIMIT);
  const held = unchanged.length - offered.length;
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
            <RemapRow
              key={p.id}
              proposal={p}
              approve={canApprove ? approveOverlayRemap : null}
            />
          ))}
        </section>
      ) : null}
      {edges.length > 0 || bulk.data || bulk.error ? (
        <section className="space-y-2" data-testid="edge-remaps">
          <h2 className="text-base font-semibold">
            Crosswalk edges ({edges.length})
          </h2>
          {sending.length > 0 ? (
            <Button
              data-testid="edge-remap-bulk-approve"
              disabled={bulk.isPending}
              onClick={() =>
                setConfirming({
                  edges: sending.map((e) => ({
                    proposal_id: e.id,
                    content_digest: e.content_digest,
                  })),
                  names: new Map(
                    sending.map((e) => [
                      e.id,
                      `${e.framework} ${e.requirement_code}`,
                    ]),
                  ),
                  of: offered.length,
                })
              }
            >
              {sending.length < offered.length
                ? `Approve first ${sending.length} of ${unchanged.length} unchanged edges`
                : held > 0
                  ? `Approve ${sending.length} of ${unchanged.length} unchanged edges`
                  : `Approve all unchanged edges (${sending.length})`}
            </Button>
          ) : null}
          {held > 0 ? (
            <p
              className="text-xs text-muted-foreground"
              data-testid="edge-remap-bulk-left-out"
            >
              {held} skipped earlier {held === 1 ? "is" : "are"} left out of the
              next batch. Reload the page to include{" "}
              {held === 1 ? "it" : "them"} again.
            </p>
          ) : null}
          {bulk.error ? (
            <p role="alert" className="text-sm text-destructive">
              {bulk.error.message}
            </p>
          ) : null}
          {/* Present before its text, so screen readers announce it. */}
          <p role="status" data-testid="edge-remap-bulk-result">
            {bulk.data ? `${bulk.data.approved_count} approved.` : null}
          </p>
          {bulk.data && bulk.data.skipped.length > 0 ? (
            <Alert data-testid="edge-remap-bulk-skipped">
              <AlertDescription>
                {bulk.data.skipped.length} skipped:{" "}
                {bulk.data.skipped
                  .map(
                    (s) =>
                      `${
                        bulk.variables?.names.get(s.proposal_id) ??
                        s.proposal_id
                      } (${s.reason})`,
                  )
                  .join("; ")}
              </AlertDescription>
            </Alert>
          ) : null}
          <Dialog
            open={confirming !== null}
            onOpenChange={(open) => (open ? null : setConfirming(null))}
          >
            <DialogPortal>
              <DialogContent>
                <DialogHeader>
                  <DialogTitle>
                    Approve {confirming?.edges.length} unchanged crosswalk{" "}
                    {confirming?.edges.length === 1 ? "edge" : "edges"}?
                  </DialogTitle>
                  <DialogDescription>
                    This is final and applies to every organisation. Only these
                    edges are approved; one that has changed since is skipped.
                    {confirming && confirming.edges.length < confirming.of
                      ? ` One approval takes ${BULK_APPROVE_LIMIT}, so ${
                          confirming.of - confirming.edges.length
                        } stay open for another.`
                      : null}
                  </DialogDescription>
                </DialogHeader>
                <DialogFooter>
                  <DialogClose render={<Button variant="outline" />}>
                    Cancel
                  </DialogClose>
                  <Button
                    data-testid="edge-remap-bulk-confirm"
                    onClick={() => {
                      if (confirming) bulk.mutate(confirming);
                      setConfirming(null);
                    }}
                  >
                    Approve
                  </Button>
                </DialogFooter>
              </DialogContent>
            </DialogPortal>
          </Dialog>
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
  /** null: the reader may see the proposal but not decide it. */
  approve:
    | ((
        id: string,
        body: { scf_id?: string; content_digest?: string },
      ) => Promise<unknown>)
    | null;
}) {
  const qc = useQueryClient();
  const radioName = useId();
  const [chosen, setChosen] = useState("");
  // As for controls: split, reused and successor-less are never defaulted.
  const explicit =
    needsExplicitAnchor(p.class) || p.successor_scf_ids.length !== 1;
  // Unchanged is the same code and title, so it needs no lookup: a release
  // can leave hundreds of them.
  const same = p.class === "unchanged";
  const legacyQ = useQuery({
    queryKey: ["scf-anchors", p.legacy_release, [p.legacy_scf_id]],
    queryFn: () => lookupAnchors(p.legacy_release, [p.legacy_scf_id]),
    enabled: !same && !p.legacy_anchor_title,
    staleTime: Infinity,
  });
  const targets = p.successor_scf_ids.slice(0, 10);
  // The successors, plus (for a reused ID) what the old code means now.
  const lookups = [
    ...new Set([
      ...targets,
      ...(p.class === "reused_id" ? [p.legacy_scf_id] : []),
    ]),
  ].slice(0, 10);
  const targetQ = useQuery({
    queryKey: ["scf-anchors", p.target_release, lookups],
    queryFn: () => lookupAnchors(p.target_release, lookups),
    enabled: !same && lookups.length > 0,
    staleTime: Infinity,
  });
  // A new successor's title must have loaded before it can be approved.
  const titled = same || lookups.length === 0 || targetQ.isSuccess;
  const code = explicit ? chosen : p.successor_scf_ids[0];
  const decide = useMutation({
    mutationFn: () =>
      approve!(p.id, {
        ...(explicit ? { scf_id: code } : {}),
        ...(p.content_digest ? { content_digest: p.content_digest } : {}),
      }),
    // Also after a refusal, so content that changed is read again.
    onSettled: () => qc.invalidateQueries({ queryKey: ["remap-proposals"] }),
  });

  const lookupError = legacyQ.error ?? targetQ.error;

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
            p.legacy_anchor_title ??
              legacyQ.data?.anchors[p.legacy_scf_id]?.name,
          )}
        </p>
        {targets.length === 0 ? (
          <p>Proposed: no successor</p>
        ) : (
          <ul aria-label="Proposed successors">
            {targets.map((c) => {
              const text = named(
                p.target_release,
                c,
                targetQ.data?.anchors[c]?.name,
              );
              return (
                <li key={c}>
                  {explicit && approve ? (
                    <label className="flex items-center gap-2">
                      <input
                        type="radio"
                        name={radioName}
                        checked={chosen === c}
                        onChange={() => setChosen(c)}
                      />
                      {text}
                    </label>
                  ) : (
                    `Proposed: ${text}`
                  )}
                </li>
              );
            })}
          </ul>
        )}
        {p.successor_scf_ids.length > targets.length ? (
          <p className="text-muted-foreground">
            And {p.successor_scf_ids.length - targets.length} more, which the
            search finds.
          </p>
        ) : null}
        {lookupError ? (
          <p role="alert" className="text-destructive">
            Could not load anchor titles: {lookupError.message}
          </p>
        ) : null}
        {p.class === "reused_id" ? (
          <p data-testid="mapping-remap-reused">
            {p.legacy_scf_id} is a reused ID. In {p.target_release} it means{" "}
            <strong>
              {targetQ.data?.anchors[p.legacy_scf_id]?.name ?? "…"}
            </strong>
            .
          </p>
        ) : null}
        {explicit && approve ? (
          <AnchorSearch
            release={p.target_release}
            chosen={chosen}
            onChoose={setChosen}
          />
        ) : null}
        {decide.error ? (
          <p role="alert" className="text-destructive">
            {decide.error.message}
          </p>
        ) : null}
        {approve ? (
          <Button
            size="sm"
            data-testid="mapping-remap-approve"
            aria-label={`Approve ${what}`}
            disabled={!code || !titled || decide.isPending}
            onClick={() => decide.mutate()}
          >
            Approve
          </Button>
        ) : null}
      </CardContent>
    </Card>
  );
}
