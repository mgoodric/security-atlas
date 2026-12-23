// The switch-tenant BFF route: what it sends to the token endpoint and the
// cookie it sets from the answer.

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { TEST_BEARER_FIXTURE } from "@/lib/test-utils/test-tokens";

const cookieStore = new Map<string, string>();
vi.mock("next/headers", () => ({
  cookies: async () => ({
    get: (name: string) => {
      const value = cookieStore.get(name);
      return value ? { name, value } : undefined;
    },
  }),
}));

import { POST } from "./route";

const TENANT = "11111111-1111-4111-8111-111111111111";

function request(headers: Record<string, string> = {}) {
  return new Request("http://web.test/api/auth/switch-tenant", {
    method: "POST",
    headers: { "Content-Type": "application/json", ...headers },
    body: JSON.stringify({ target_tenant_id: TENANT }),
  });
}

describe("POST /api/auth/switch-tenant", () => {
  const fetchMock = vi.fn();

  beforeEach(() => {
    cookieStore.set("atlas_jwt", TEST_BEARER_FIXTURE);
    fetchMock.mockReset();
    fetchMock.mockResolvedValue(
      Response.json({ access_token: "new", expires_in: 90 }),
    );
    vi.stubGlobal("fetch", fetchMock);
  });
  afterEach(() => vi.unstubAllGlobals());

  test("the cookie lives as long as the new token", async () => {
    const res = await POST(request());
    expect(res.status).toBe(200);
    expect(res.headers.get("set-cookie")).toContain("Max-Age=90");
  });

  test("forwards the browser's address to the token endpoint", async () => {
    // The mark web/peer-chain.cjs leaves once X-Forwarded-For is vetted.
    const vetted = Symbol.for("security-atlas.peer-chain");
    const g = globalThis as unknown as Record<symbol, unknown>;
    g[vetted] = true;
    try {
      await POST(request({ "x-forwarded-for": "203.0.113.7" }));
    } finally {
      delete g[vetted];
    }
    expect(fetchMock.mock.calls[0][1].headers["X-Forwarded-For"]).toBe(
      "203.0.113.7",
    );
  });
});
