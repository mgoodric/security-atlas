// #3391 — the revoke route tells a lost platform connection from a refusal.

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { mockNextServer } from "@/lib/test-utils/next-mocks";

vi.mock("next/server", () => mockNextServer());

vi.mock("next/headers", () => ({
  cookies: () =>
    Promise.resolve({ get: () => ({ value: "test-bearer-3391" }) }),
}));

import { POST } from "./route";

const ID = "key_11111111-1111-4111-8111-111111111111";

function revoke() {
  return POST({} as never, { params: Promise.resolve({ id: ID }) });
}

describe("POST /api/admin/credentials/{id}/revoke", () => {
  beforeEach(() => {
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });
  afterEach(() => vi.restoreAllMocks());

  test("marks a lost platform connection as unconfirmed", async () => {
    vi.spyOn(globalThis, "fetch").mockRejectedValueOnce(
      new TypeError("fetch failed"),
    );
    const res = await revoke();
    expect(res.status).toBe(500);
    expect(await res.json()).toMatchObject({ unconfirmed: true });
  });

  test("passes a refusal through, unmarked", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify({ error: "admin credential required" }), {
        status: 403,
        headers: { "Content-Type": "application/json" },
      }),
    );
    const res = await revoke();
    expect(res.status).toBe(403);
    expect(await res.json()).toEqual({ error: "admin credential required" });
  });
});
