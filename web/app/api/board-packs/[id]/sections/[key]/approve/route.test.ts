import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("next/headers", () => ({
  cookies: async () => ({ get: () => ({ value: "invented-token" }) }),
}));

import { POST } from "./route";

const params = Promise.resolve({
  id: "11111111-1111-4111-8111-111111111111",
  key: "asks",
});

describe("approve board-pack section proxy", () => {
  afterEach(() => vi.unstubAllGlobals());

  async function forwarded(init: RequestInit): Promise<unknown> {
    const upstream = vi.fn<
      (url: string, init: RequestInit) => Promise<Response>
    >(async () => Response.json({ error: "changed" }, { status: 409 }));
    vi.stubGlobal("fetch", upstream);
    const res = await POST(
      new Request("http://localhost/x", { method: "POST", ...init }),
      { params },
    );
    expect(res.status).toBe(409);
    return JSON.parse(upstream.mock.calls[0][1].body as string);
  }

  it("forwards the hash of the section that was shown", async () => {
    expect(
      await forwarded({ body: JSON.stringify({ content_hash: "abc" }) }),
    ).toEqual({ content_hash: "abc" });
  });

  it("sends an empty hash when the browser sent none", async () => {
    expect(await forwarded({})).toEqual({ content_hash: "" });
  });
});
