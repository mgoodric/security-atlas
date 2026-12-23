// #3256 — the notifications list proxy forwards paging and nothing else.

import { beforeEach, describe, expect, test, vi } from "vitest";
import { mockNextServer } from "../../../../lib/test-utils/next-mocks";

vi.mock("next/headers", () => ({
  cookies: async () => ({ get: () => ({ value: "test-bearer" }) }),
}));

vi.mock("next/server", () => mockNextServer());

import { GET } from "./route";

async function upstreamURL(query: string): Promise<string> {
  const fetchSpy = vi
    .spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(new Response("{}", { status: 200 }));
  await GET(new Request(`http://localhost/api/audit/notifications${query}`));
  return String(fetchSpy.mock.calls[0][0]);
}

describe("GET /api/audit/notifications", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });

  test("forwards limit and cursor", async () => {
    expect(await upstreamURL("?limit=50&cursor=0_1_abc")).toBe(
      "http://atlas:8080/v1/me/notifications?limit=50&cursor=0_1_abc",
    );
  });

  test("drops every other parameter", async () => {
    expect(await upstreamURL("?recipient=someone")).toBe(
      "http://atlas:8080/v1/me/notifications",
    );
  });
});
