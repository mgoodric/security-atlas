// #3231 — vitest coverage for the mark-notification-read BFF proxy.

import { beforeEach, describe, expect, test, vi } from "vitest";
import { mockNextServer } from "../../../../../lib/test-utils/next-mocks";

const cookieStore = new Map<string, string>();

vi.mock("next/headers", () => ({
  cookies: async () => ({
    get: (name: string) =>
      cookieStore.has(name) ? { value: cookieStore.get(name) } : undefined,
  }),
}));

vi.mock("next/server", () => mockNextServer());

import { PATCH } from "./route";

const ID = "33333333-3333-3333-3333-333333330001";

function patch(id: string) {
  return PATCH(
    new Request(`http://localhost/api/notifications/${id}/read`, {
      method: "PATCH",
    }),
    { params: Promise.resolve({ id }) },
  );
}

describe("PATCH /api/notifications/[id]/read", () => {
  beforeEach(() => {
    cookieStore.clear();
    vi.restoreAllMocks();
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });

  test("returns 401 without a session and calls nothing", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch");
    expect((await patch(ID)).status).toBe(401);
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  test("refuses an id that is not a UUID", async () => {
    cookieStore.set("atlas_jwt", "test-bearer");
    const fetchSpy = vi.spyOn(globalThis, "fetch");
    expect((await patch("..%2Fadmin")).status).toBe(400);
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  test("forwards the PATCH with the bearer and passes the status through", async () => {
    cookieStore.set("atlas_jwt", "test-bearer");
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(
        new Response('{"error":"not found"}', { status: 404 }),
      );
    expect((await patch(ID)).status).toBe(404);
    const [url, init] = fetchSpy.mock.calls[0];
    expect(url).toBe(`http://atlas:8080/v1/me/notifications/${ID}/read`);
    expect(init?.method).toBe("PATCH");
    expect(new Headers(init?.headers).get("authorization")).toBe(
      "Bearer test-bearer",
    );
  });
});
