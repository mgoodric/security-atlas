// #3329 — the remap approval BFF routes: only scf_id reaches the platform,
// with the caller's own bearer; a non-UUID id never leaves the web server.

import { beforeEach, describe, expect, test, vi } from "vitest";
import { mockNextServer } from "../../../../../../lib/test-utils/next-mocks";

vi.mock("next/server", () => mockNextServer());

vi.mock("next/headers", () => ({
  cookies: () => Promise.resolve({ get: () => ({ value: "reviewer-bearer" }) }),
}));

import { POST as approveEdges } from "../../../../admin/crosswalk-edge-remap-proposals/approve-unchanged/route";
import { POST as approveEdge } from "../../../../admin/crosswalk-edge-remap-proposals/[id]/approve/route";
import { POST as approveOverlay } from "./route";

const ID = "00000000-0000-4000-8000-000000003329";

const request = (body: unknown) =>
  new Request("http://web/approve", {
    method: "POST",
    body: JSON.stringify(body),
  });

function upstream(status: number) {
  return vi
    .spyOn(globalThis, "fetch")
    .mockResolvedValue(new Response("{}", { status }));
}

function sent(spy: ReturnType<typeof upstream>) {
  const [url, init] = spy.mock.calls[0] as [string, RequestInit];
  return {
    url: String(url),
    auth: (init.headers as Record<string, string>).Authorization,
    body: init.body,
  };
}

describe("remap approval BFF routes", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    delete process.env.NEXT_PUBLIC_API_BASE_URL;
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });

  test.each([
    ["overlay", approveOverlay, "mapping-overlays/remap-proposals"],
    ["edge", approveEdge, "admin/crosswalk-edge-remap-proposals"],
  ])("%s approve forwards scf_id only", async (_, post, path) => {
    const spy = upstream(200);
    const res = await post(request({ scf_id: "GOV-01", decided_by: "x" }), {
      params: Promise.resolve({ id: ID }),
    });
    expect(res.status).toBe(200);
    expect(sent(spy)).toEqual({
      url: `http://atlas:8080/v1/${path}/${ID}/approve`,
      auth: "Bearer reviewer-bearer",
      body: JSON.stringify({ scf_id: "GOV-01" }),
    });
  });

  test("edge approve forwards the content digest the person was shown", async () => {
    const spy = upstream(200);
    await approveEdge(request({ content_digest: "abc", decided_by: "x" }), {
      params: Promise.resolve({ id: ID }),
    });
    expect(sent(spy).body).toBe(JSON.stringify({ content_digest: "abc" }));
  });

  test.each([
    ["overlay", approveOverlay],
    ["edge", approveEdge],
  ])("%s approve refuses a non-UUID id", async (_, post) => {
    const spy = upstream(200);
    const res = await post(request({}), {
      params: Promise.resolve({ id: ".." }),
    });
    expect(res.status).toBe(400);
    expect(spy).not.toHaveBeenCalled();
  });

  test("bulk edge approval is one POST of the shown ids, and a 403 passes through", async () => {
    const spy = upstream(403);
    const res = await approveEdges(
      request({ proposals: [ID], decided_by: "x" }),
    );
    expect(res.status).toBe(403);
    expect(spy).toHaveBeenCalledTimes(1);
    expect(sent(spy)).toEqual({
      url: "http://atlas:8080/v1/admin/crosswalk-edge-remap-proposals/approve-unchanged",
      auth: "Bearer reviewer-bearer",
      body: JSON.stringify({ proposals: [ID] }),
    });
  });
});
