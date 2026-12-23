// #3226 — the two password BFF routes: the session guard, what is forwarded,
// and that a response carrying a link is never cached.

import { afterEach, describe, expect, test, vi } from "vitest";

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

import { POST as issueReset } from "../../admin/users/[id]/password-reset/route";
import { POST as changePassword } from "./route";

const ID = "22222222-2222-4222-8222-222222222222";

const change = () =>
  changePassword(
    new Request("http://web/api/me/password", {
      method: "POST",
      body: JSON.stringify({
        current_password: "old",
        new_password: "new",
        extra: "dropped",
      }),
    }),
  );
const issue = (id: string) =>
  issueReset(new Request("http://web/x", { method: "POST" }), {
    params: Promise.resolve({ id }),
  });

describe("password BFF routes", () => {
  afterEach(() => {
    cookieStore.clear();
    vi.unstubAllGlobals();
  });

  test("without a session nothing reaches the platform", async () => {
    const spy = vi.fn();
    vi.stubGlobal("fetch", spy);
    expect((await change()).status).toBe(401);
    expect((await issue(ID)).status).toBe(401);
    expect(spy).not.toHaveBeenCalled();
  });

  test("a change forwards only the two passwords", async () => {
    cookieStore.set(ATLAS_JWT_COOKIE, "jwt");
    const spy = vi.fn<(url: string, init: RequestInit) => Promise<Response>>(
      async () => new Response(null, { status: 204 }),
    );
    vi.stubGlobal("fetch", spy);
    expect((await change()).status).toBe(204);
    expect(spy.mock.calls[0][0]).toMatch(/\/v1\/me\/password$/);
    expect(JSON.parse(String(spy.mock.calls[0][1].body))).toEqual({
      current_password: "old",
      new_password: "new",
    });
  });

  test("an issued link is not cached, and a bad id is refused here", async () => {
    cookieStore.set(ATLAS_JWT_COOKIE, "jwt");
    const spy = vi.fn(async () =>
      Response.json({ token: "t.s" }, { status: 201 }),
    );
    vi.stubGlobal("fetch", spy);
    expect((await issue("..")).status).toBe(400);
    expect(spy).not.toHaveBeenCalled();
    const res = await issue(ID);
    expect(res.status).toBe(201);
    expect(res.headers.get("Cache-Control")).toBe("no-store");
  });
});
