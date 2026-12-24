// #3327 — the rename and remove BFF routes check the bearer and the id and
// pass the platform's answer through.

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { mockNextServer } from "../../../../lib/test-utils/next-mocks";
import { TEST_BEARER_DEFAULT } from "../../../../lib/test-utils/test-tokens";

vi.mock("next/server", () => mockNextServer());

const mockCookieGet = vi.fn();

vi.mock("next/headers", () => ({
  cookies: () => Promise.resolve({ get: mockCookieGet }),
}));

import { POST as versionPreview } from "../versions/[id]/removal/route";
import { DELETE as removeVersion } from "../versions/[id]/route";
import { POST as preview } from "./removal/route";
import { DELETE, PATCH } from "./route";

const ID = "00000000-0000-0000-0000-000000003327";
const params = { params: Promise.resolve({ id: ID }) };

function request(search = "", body?: unknown) {
  return {
    nextUrl: new URL(`http://web/x${search}`),
    json: () => Promise.resolve(body),
  } as never;
}

describe("framework rename and remove BFF routes", () => {
  beforeEach(() => {
    mockCookieGet.mockReset();
    mockCookieGet.mockReturnValue({ value: TEST_BEARER_DEFAULT });
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });
  afterEach(() => vi.restoreAllMocks());

  for (const [name, call, method, path] of [
    [
      "rename",
      () => PATCH(request("", { name: "New" }), params),
      "PATCH",
      `/v1/frameworks/${ID}`,
    ],
    [
      "remove",
      () => DELETE(request("?confirm=A%26B&digest=d1"), params),
      "DELETE",
      `/v1/frameworks/${ID}?confirm=A%26B&digest=d1`,
    ],
    [
      "preview",
      () => preview(request(), params),
      "POST",
      `/v1/frameworks/${ID}/removal`,
    ],
    [
      "version remove",
      () => removeVersion(request("?confirm=2&digest=d2"), params),
      "DELETE",
      `/v1/frameworks/versions/${ID}?confirm=2&digest=d2`,
    ],
    [
      "version preview",
      () => versionPreview(request(), params),
      "POST",
      `/v1/frameworks/versions/${ID}/removal`,
    ],
  ] as const) {
    test(`${name} forwards to the platform`, async () => {
      const spy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
        new Response('{"uses":[]}', {
          status: 409,
          headers: { "Content-Type": "application/json" },
        }),
      );
      const res = await call();
      expect(res.status).toBe(409);
      const [url, init] = spy.mock.calls[0];
      expect(String(url)).toBe(`http://atlas:8080${path}`);
      expect(init?.method).toBe(method);
    });
  }

  test("a bad id never reaches the platform", async () => {
    const spy = vi.spyOn(globalThis, "fetch");
    const res = await DELETE(request(), {
      params: Promise.resolve({ id: "nope" }),
    });
    expect(res.status).toBe(400);
    expect(spy).not.toHaveBeenCalled();
  });
});
