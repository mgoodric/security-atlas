// #3229 — the proposal client: who decided first, a refusal's reason, and
// where an applied proposal's record is.

import { afterEach, describe, expect, it, vi } from "vitest";

import { approvalHref } from "./approvals";
import { decideProposal, proposalResultLink, type Proposal } from "./proposals";

const ID = "00000000-0000-0000-0000-000000003229";

function answer(status: number, body: unknown) {
  const fetchMock = vi.fn<typeof fetch>(
    async () => new Response(JSON.stringify(body), { status }),
  );
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

afterEach(() => vi.unstubAllGlobals());

describe("decideProposal", () => {
  it("sends a rejection's reason and reports done", async () => {
    const fetchMock = answer(200, { proposal: {} });
    await expect(decideProposal(ID, "reject", { reason: "no" })).resolves.toBe(
      "done",
    );
    expect(fetchMock.mock.calls[0]?.[0]).toBe(
      `/api/approvals/proposals/${ID}/reject`,
    );
    expect(fetchMock.mock.calls[0]?.[1]?.body).toBe('{"reason":"no"}');
  });

  it("tells a decision someone else made from a failed apply", async () => {
    answer(409, { error: "not pending", code: "already_decided" });
    await expect(decideProposal(ID, "confirm", {})).resolves.toBe(
      "already_decided",
    );
    answer(409, {
      error: "The module is switched off.",
      code: "module_switched_off",
    });
    await expect(decideProposal(ID, "confirm", {})).rejects.toThrow(
      /switched off/,
    );
  });

  it("sends the reviewed version and prefers the plain message", async () => {
    const fetchMock = answer(400, {
      error: "apply: apply create_risk: title is required",
      message: "Part of this proposal is not valid.",
      code: "invalid_input",
    });
    await expect(
      decideProposal(ID, "confirm", { reviewVersion: "abc" }),
    ).rejects.toThrow("Part of this proposal is not valid.");
    expect(fetchMock.mock.calls[0]?.[1]?.body).toBe('{"review_version":"abc"}');
  });
});

describe("proposalResultLink", () => {
  const applied = (tool_name: string): Proposal => ({
    id: ID,
    tool_name,
    tool_input: {},
    state: "applied",
    applied_subject: "s",
    ai_model_name: "m",
    ai_model_version: "v",
    created_by: "c",
    created_at: "2026-01-01T00:00:00Z",
  });

  it("links the record each tool writes", () => {
    expect(proposalResultLink(applied("create_risk"))?.href).toBe("/risks/s");
    expect(proposalResultLink(applied("push_evidence"))?.href).toBe(
      "/evidence/s",
    );
    expect(
      proposalResultLink({ ...applied("create_risk"), state: "rejected" }),
    ).toBeNull();
  });

  it("is reached from the queue row", () => {
    expect(
      approvalHref({
        type: "ai_proposal",
        id: ID,
        title: "t",
        requested_by: "u",
        self_approval: false,
      }),
    ).toBe(`/approvals/proposals/${ID}`);
  });
});
