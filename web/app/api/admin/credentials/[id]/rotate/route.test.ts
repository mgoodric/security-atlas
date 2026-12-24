// #3384 — a refused rotate reaches the browser with the platform's words.

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { mockNextServer } from "@/lib/test-utils/next-mocks";

vi.mock("next/server", () => mockNextServer());

vi.mock("next/headers", () => ({
  cookies: () =>
    Promise.resolve({ get: () => ({ value: "test-bearer-3384" }) }),
}));

import { POST } from "./route";

const ID = "key_11111111-1111-4111-8111-111111111111";

function rotate() {
  return POST({} as never, { params: Promise.resolve({ id: ID }) });
}

function upstream(status: number, error: string) {
  vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
    new Response(JSON.stringify({ error }), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

describe("POST /api/admin/credentials/{id}/rotate", () => {
  beforeEach(() => {
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });
  afterEach(() => vi.restoreAllMocks());

  test("passes a refusal's message and status through", async () => {
    const msg =
      "a calendar feed token cannot be rotated; revoke it and subscribe to the calendar again";
    upstream(403, msg);
    const res = await rotate();
    expect(res.status).toBe(403);
    expect(await res.json()).toEqual({ error: msg });
  });

  test("marks a lost platform connection as unconfirmed (#3391)", async () => {
    vi.spyOn(globalThis, "fetch").mockRejectedValueOnce(
      new TypeError("fetch failed"),
    );
    const res = await rotate();
    expect(res.status).toBe(500);
    expect(await res.json()).toMatchObject({ unconfirmed: true });
  });

  test("does not mark the platform's own 500 (#3391)", async () => {
    upstream(500, "pq: boom");
    expect(await (await rotate()).json()).not.toHaveProperty("unconfirmed");
  });

  test("keeps a server failure's body out of the response", async () => {
    upstream(500, "pq: connection refused");
    const res = await rotate();
    expect(res.status).toBe(500);
    expect(JSON.stringify(await res.json())).not.toContain("pq:");
  });
});
