// #3224 — the /api/me/api-keys BFF routes.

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
import { DELETE } from "./[id]/route";
import { GET, POST } from "./route";

const KEY_ID = "key_aaaaaaaa-0000-0000-0000-000000000001";
const ctx = (id: string) => ({ params: Promise.resolve({ id }) });
const post = (body: string) =>
  new Request("http://localhost/api/me/api-keys", { method: "POST", body });

describe("/api/me/api-keys", () => {
  beforeEach(() => {
    cookieStore.clear();
    vi.restoreAllMocks();
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });

  test("answers 401 without a session, sending nothing upstream", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch");
    expect((await GET()).status).toBe(401);
    expect((await POST(post("{}"))).status).toBe(401);
    expect((await DELETE(post(""), ctx(KEY_ID))).status).toBe(401);
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  test("POST forwards the body and the key answer is not cacheable", async () => {
    cookieStore.set(ATLAS_JWT_COOKIE, "test-bearer");
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ bearer_token: "k" }), { status: 201 }),
      );
    const res = await POST(post(JSON.stringify({ ttl_seconds: 60 })));
    expect(res.status).toBe(201);
    expect(res.headers.get("Cache-Control")).toBe("no-store");
    const [url, init] = fetchSpy.mock.calls[0];
    expect(url).toBe("http://atlas:8080/v1/me/api-keys");
    expect(init?.body).toBe(JSON.stringify({ ttl_seconds: 60 }));
  });

  test("POST refuses a body that is not JSON", async () => {
    cookieStore.set(ATLAS_JWT_COOKIE, "test-bearer");
    expect((await POST(post("nope"))).status).toBe(400);
  });

  test("DELETE forwards a key id and refuses anything else", async () => {
    cookieStore.set(ATLAS_JWT_COOKIE, "test-bearer");
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    expect((await DELETE(post(""), ctx(".."))).status).toBe(400);
    expect((await DELETE(post(""), ctx(KEY_ID))).status).toBe(204);
    expect(fetchSpy.mock.calls).toHaveLength(1);
    expect(fetchSpy.mock.calls[0][0]).toBe(
      `http://atlas:8080/v1/me/api-keys/${KEY_ID}`,
    );
  });
});
