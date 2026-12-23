"use client";

// #3229 — /approvals/proposals/{id}: one change an AI assistant proposed,
// and the decision on it.
//
// The platform says what the proposal would change and whether the caller
// may decide it (can_decide); the decision routes apply their own gate
// again. Every value is model output or record data and is rendered as a
// React text node, never as markdown or HTML.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import Link from "next/link";
import { notFound } from "next/navigation";
import { use, useEffect, useRef, useState } from "react";

import { useSessionTenant } from "@/components/session-tenant-context";
import { PageShell } from "@/components/shell/page-shell";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button, buttonVariants } from "@/components/ui/button";
import { Person } from "@/components/ui/person";
import { Timestamp } from "@/components/ui/timestamp";
import { invalidateApprovals } from "@/lib/api/approvals";
import { APIError } from "@/lib/api/base";
import {
  decideProposal,
  fetchProposal,
  proposalResultLink,
  type Proposal,
  type ProposalChange,
  type ProposalDecision,
} from "@/lib/api/proposals";
import { visible } from "@/lib/visible";

const DECIDED_TITLES = {
  applied: "Approved and applied",
  rejected: "Rejected",
  withdrawn: "Withdrawn",
} as const;

export default function ProposalPage({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = use(params);
  const tenantId = useSessionTenant();
  const qc = useQueryClient();
  const [reason, setReason] = useState("");
  const [rejecting, setRejecting] = useState(false);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const [beaten, setBeaten] = useState(false);
  // #3229: Reject and Cancel remove the button that had focus, so focus
  // moves to the reason box, and back to Reject.
  const reasonRef = useRef<HTMLTextAreaElement>(null);
  const rejectRef = useRef<HTMLButtonElement>(null);
  const wasRejecting = useRef(false);
  useEffect(() => {
    if (rejecting) reasonRef.current?.focus();
    else if (wasRejecting.current) rejectRef.current?.focus();
    wasRejecting.current = rejecting;
  }, [rejecting]);

  const q = useQuery({
    queryKey: ["ai-proposal", tenantId ?? "", id],
    queryFn: () => fetchProposal(id),
    enabled: !!tenantId,
    refetchOnMount: "always",
    retry: false,
  });
  if (q.error instanceof APIError && [400, 404].includes(q.error.status)) {
    notFound();
  }

  const proposal = q.data?.proposal;
  const review = q.data?.review;
  const pending = proposal?.state === "ai_proposed";

  async function decide(decision: ProposalDecision) {
    if (decision === "reject" && !reason.trim()) {
      setFailure("Give a reason for rejecting it.");
      return;
    }
    setFailure(null);
    setBusy(true);
    try {
      const out = await decideProposal(id, decision, {
        reason: reason.trim(),
        reviewVersion: review?.version,
      });
      setBeaten(out === "already_decided");
      await q.refetch();
    } catch (err) {
      setFailure((err as Error).message);
      // The values may be what moved: show them as they are now.
      await q.refetch();
    } finally {
      setBusy(false);
      void invalidateApprovals(qc);
      void qc.invalidateQueries({ queryKey: ["needs-attention"] });
    }
  }

  return (
    <PageShell
      width="reading"
      title="AI proposal"
      subtitle={review?.summary}
      data-testid="proposal-page"
      actions={
        <Link
          href="/approvals"
          className={buttonVariants({ variant: "outline" })}
        >
          Back to approvals
        </Link>
      }
      bodyClassName="space-y-4"
    >
      {q.isPending ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : q.isError ? (
        <Alert variant="destructive" data-testid="proposal-load-error">
          <AlertTitle>Could not load the proposal</AlertTitle>
          <AlertDescription>{(q.error as Error).message}</AlertDescription>
        </Alert>
      ) : proposal ? (
        <>
          <Provenance proposal={proposal} />
          {beaten ? (
            <Alert data-testid="proposal-already-decided">
              <AlertTitle>This was already decided</AlertTitle>
              <AlertDescription>
                Your decision was not recorded.
              </AlertDescription>
            </Alert>
          ) : null}
          {review?.blocked ? (
            <Alert variant="destructive" data-testid="proposal-blocked">
              <AlertTitle>This proposal cannot be applied now</AlertTitle>
              <AlertDescription className="break-words">
                {review.blocked}
              </AlertDescription>
            </Alert>
          ) : null}
          {pending && q.data?.can_decide && !review ? (
            <Alert data-testid="proposal-unavailable">
              <AlertTitle>The details could not be loaded</AlertTitle>
              <AlertDescription>
                Reload to try again, or reject the proposal.
              </AlertDescription>
            </Alert>
          ) : null}
          {review ? <Changes changes={review.changes} /> : null}
          {pending ? null : <Outcome proposal={proposal} />}
          {failure ? (
            <Alert variant="destructive" data-testid="proposal-failure">
              <AlertTitle>Not done</AlertTitle>
              <AlertDescription className="break-words">
                {failure}
              </AlertDescription>
            </Alert>
          ) : null}
          {pending && q.data?.can_decide ? (
            <div className="space-y-3">
              {rejecting ? (
                <div className="space-y-1">
                  <label
                    htmlFor="proposal-reason"
                    className="text-sm font-medium"
                  >
                    Reason for rejecting
                  </label>
                  <textarea
                    id="proposal-reason"
                    ref={reasonRef}
                    value={reason}
                    onChange={(e) => setReason(e.target.value)}
                    rows={3}
                    maxLength={2000}
                    className="w-full rounded-md border bg-background px-2 py-1 text-sm"
                    data-testid="proposal-reason"
                  />
                </div>
              ) : null}
              <div className="flex flex-wrap gap-2">
                {rejecting ? (
                  <>
                    <Button
                      variant="destructive"
                      disabled={busy}
                      onClick={() => void decide("reject")}
                      data-testid="proposal-reject-confirm"
                    >
                      Reject proposal
                    </Button>
                    <Button
                      variant="outline"
                      disabled={busy}
                      onClick={() => setRejecting(false)}
                    >
                      Cancel
                    </Button>
                  </>
                ) : (
                  <>
                    {review && !review.blocked ? (
                      <Button
                        disabled={busy}
                        onClick={() => void decide("confirm")}
                        data-testid="proposal-approve"
                      >
                        Approve
                      </Button>
                    ) : null}
                    <Button
                      ref={rejectRef}
                      variant="outline"
                      disabled={busy}
                      onClick={() => setRejecting(true)}
                      data-testid="proposal-reject"
                    >
                      Reject
                    </Button>
                  </>
                )}
              </div>
            </div>
          ) : null}
        </>
      ) : null}
    </PageShell>
  );
}

function Provenance({ proposal }: { proposal: Proposal }) {
  return (
    <div className="space-y-1 text-sm" data-testid="proposal-provenance">
      <Badge variant="outline">AI-assisted</Badge>
      <p>
        Proposed by an AI assistant acting for{" "}
        <Person id={proposal.created_by_principal ?? proposal.created_by} />
      </p>
      <p className="text-muted-foreground">
        Model {visible(proposal.ai_model_name)}, version{" "}
        {visible(proposal.ai_model_version)}. Filed{" "}
        <Timestamp value={proposal.created_at} />
      </p>
    </div>
  );
}

const valueClass = "break-words whitespace-pre-wrap";

function Changes({ changes }: { changes: ProposalChange[] }) {
  return (
    <dl className="divide-y rounded-md border" data-testid="proposal-changes">
      {changes.map((c, i) => (
        <div key={i} className="space-y-1 px-4 py-3 text-sm">
          <dt className="font-medium break-words">{c.field}</dt>
          {c.current === c.proposed ? (
            <dd className={valueClass}>
              {c.proposed}
              <span className="text-muted-foreground"> (unchanged)</span>
            </dd>
          ) : c.current === undefined ? (
            <dd className={valueClass}>{c.proposed}</dd>
          ) : (
            <dd className="grid gap-2 sm:grid-cols-2">
              <div>
                <p className="text-xs text-muted-foreground">Current</p>
                <p className={valueClass}>{c.current}</p>
              </div>
              <div>
                <p className="text-xs text-muted-foreground">Proposed</p>
                <p className={valueClass}>{c.proposed}</p>
              </div>
            </dd>
          )}
        </div>
      ))}
    </dl>
  );
}

function Outcome({ proposal }: { proposal: Proposal }) {
  const state = proposal.state as keyof typeof DECIDED_TITLES;
  const link = proposalResultLink(proposal);
  return (
    <Alert data-testid="proposal-outcome" data-state={state}>
      <AlertTitle>{DECIDED_TITLES[state]}</AlertTitle>
      <AlertDescription className="break-words">
        {state === "rejected" && proposal.reject_reason
          ? `Reason: ${visible(proposal.reject_reason)}`
          : null}
        {state === "withdrawn"
          ? "The person it was filed for withdrew it."
          : null}
        {link ? (
          <Link
            href={link.href}
            className="underline"
            data-testid="proposal-result-link"
          >
            {link.label}
          </Link>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}
