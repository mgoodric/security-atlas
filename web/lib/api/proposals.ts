// #3229 — one AI write proposal and the decision on it.
//
// Every string here comes from a model or from a record; the page shows
// them as text only.

import { APIError } from "./base";
import { upstreamErrorMessage } from "./_shared";

export type ProposalState =
  | "ai_proposed"
  | "applied"
  | "rejected"
  | "withdrawn";

export type Proposal = {
  id: string;
  tool_name: string;
  tool_input: Record<string, unknown>;
  state: ProposalState;
  ai_model_name: string;
  ai_model_version: string;
  applied_subject?: string;
  reject_reason?: string;
  created_by: string;
  /** Who the assistant acted for; absent on old rows. */
  created_by_principal?: string;
  created_at: string;
};

export type ProposalChange = {
  field: string;
  /** Absent when the proposal creates a record. */
  current?: string;
  proposed: string;
};

export type ProposalDetail = {
  proposal: Proposal;
  can_decide: boolean;
  /** Sent to those who can decide, while the proposal is pending. */
  review?: {
    summary: string;
    changes: ProposalChange[];
    /** Names this content; an approval sends it back. */
    version: string;
    /** Why the platform would refuse the input; absent when it can be tried. */
    blocked?: string;
  };
};

export type ProposalDecision = "confirm" | "reject";

async function readProposal<T>(res: Response): Promise<T> {
  if (!res.ok) {
    throw new APIError(res.status, await upstreamErrorMessage(res.clone()));
  }
  return (await res.json()) as T;
}

const path = (id: string) =>
  `/api/approvals/proposals/${encodeURIComponent(id)}`;

export async function fetchProposal(id: string): Promise<ProposalDetail> {
  return readProposal(await fetch(path(id), { cache: "no-store" }));
}

/**
 * The outcome of a decision. "already_decided" is someone else getting
 * there first: the caller reads the proposal again to say what they did.
 * Any other refusal throws with the platform's plain message, and the
 * proposal stays pending. reason goes with a rejection; reviewVersion, the
 * review on screen, with an approval.
 */
export async function decideProposal(
  id: string,
  decision: ProposalDecision,
  { reason, reviewVersion }: { reason?: string; reviewVersion?: string },
): Promise<"done" | "already_decided"> {
  const res = await fetch(`${path(id)}/${decision}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(
      decision === "reject" ? { reason } : { review_version: reviewVersion },
    ),
  });
  if (!res.ok) {
    const body = (await res
      .clone()
      .json()
      .catch(() => null)) as { code?: string; message?: string } | null;
    if (res.status === 409 && body?.code === "already_decided") {
      return "already_decided";
    }
    if (body?.message) {
      throw new APIError(res.status, body.message, body.code);
    }
  }
  await readProposal(res);
  return "done";
}

/** Where the record an applied proposal wrote can be read. */
export function proposalResultLink(
  p: Proposal,
): { href: string; label: string } | null {
  if (p.state !== "applied" || !p.applied_subject) return null;
  const id = encodeURIComponent(p.applied_subject);
  switch (p.tool_name) {
    case "create_risk":
    case "update_risk_treatment":
    case "link_child_risks":
    case "unlink_child_risk":
      return { href: `/risks/${id}`, label: "Open the risk" };
    case "push_evidence":
    case "update_control_state":
      return { href: `/evidence/${id}`, label: "Open the evidence record" };
    default:
      return null;
  }
}
