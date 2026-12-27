// #3530 — the GET BFF passes the ended grants through with the holders.

import { beforeEach, describe, expect, test, vi } from "vitest";
import { mockNextServer } from "../../../../lib/test-utils/next-mocks";

const cookieStore = new Map<string, string>();

vi.mock("next/headers", () => ({
  cookies: async () => ({
    get: (name: string) =>
      cookieStore.has(name) ? { value: cookieStore.get(name) } : undefined,
  }),
}));

vi.mock("next/server", () => mockNextServer());

import { ATLAS_JWT_COOKIE } from "@/lib/auth";
import { GET } from "./route";

const HOLDER = { user_id: "u1", granted_at: "2026-05-21T10:00:00Z" };
const ENDED = { id: "a1", user_id: "u2", ended_at: "2026-05-22T10:00:00Z" };

function upstream(body: unknown, status = 200) {
  vi.spyOn(globalThis, "fetch").mockResolvedValue(
    new Response(JSON.stringify(body), { status }),
  );
}

describe("GET /api/admin/super-admins", () => {
  beforeEach(() => {
    cookieStore.clear();
    cookieStore.set(ATLAS_JWT_COOKIE, "test-bearer");
    vi.restoreAllMocks();
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });

  test("returns the holders and the ended grants", async () => {
    upstream({ items: [HOLDER], ended: [ENDED] });
    const res = await GET();
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ items: [HOLDER], ended: [ENDED] });
  });

  test("keeps an empty ended list empty", async () => {
    upstream({ items: [HOLDER], ended: [] });
    const res = await GET();
    expect(await res.json()).toEqual({ items: [HOLDER], ended: [] });
  });

  test.each([{}, { ended: null }])(
    "does not report a missing ended list as empty: %o",
    async (extra) => {
      upstream({ items: [HOLDER], ...extra });
      const res = await GET();
      expect(await res.json()).toEqual({ items: [HOLDER], ended: null });
    },
  );

  test("passes a refusal through with no list", async () => {
    upstream({ error: "super_admin required" }, 403);
    const res = await GET();
    expect(res.status).toBe(403);
    expect(await res.json()).not.toHaveProperty("ended");
  });
});
