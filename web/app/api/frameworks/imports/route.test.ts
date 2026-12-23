// #3219 — the framework upload and preview BFF routes check the bearer and
// the size before buffering, and forward the form to the platform.

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { mockNextServer } from "../../../../lib/test-utils/next-mocks";
import { TEST_BEARER_DEFAULT } from "../../../../lib/test-utils/test-tokens";
import { multipartRequest } from "../../../../lib/test-utils/upload-requests";

vi.mock("next/server", () => mockNextServer());

const mockCookieGet = vi.fn();

vi.mock("next/headers", () => ({
  cookies: () => Promise.resolve({ get: mockCookieGet }),
}));

import { POST as preview } from "./preview/route";
import { POST as upload } from "./route";

describe("framework import BFF routes", () => {
  beforeEach(() => {
    mockCookieGet.mockReset();
    mockCookieGet.mockReturnValue({ value: TEST_BEARER_DEFAULT });
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });
  afterEach(() => vi.restoreAllMocks());

  for (const [name, route, path] of [
    ["upload", upload, "/v1/frameworks/imports"],
    ["preview", preview, "/v1/frameworks/imports/preview"],
  ] as const) {
    test(`${name} forwards the form and passes the answer through`, async () => {
      const spy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
        new Response("{}", {
          status: 409,
          headers: { "Content-Type": "application/json" },
        }),
      );
      const form = new FormData();
      form.append("name", "House rules");
      form.append("column_map", "code=Key");
      const res = await route((await multipartRequest(form)) as never);
      expect(res.status).toBe(409);
      const [url, init] = spy.mock.calls[0];
      expect(String(url)).toBe(`http://atlas:8080${path}`);
      expect((init?.body as FormData).get("column_map")).toBe("code=Key");
      expect((init?.headers as Record<string, string>).Authorization).toBe(
        `Bearer ${TEST_BEARER_DEFAULT}`,
      );
    });

    test(`${name} refuses before reading: no bearer, oversize`, async () => {
      const spy = vi.spyOn(globalThis, "fetch");
      const formData = vi.fn();
      const req = {
        headers: new Headers({
          "content-type": "multipart/form-data; boundary=x",
          "content-length": String(6 << 20),
        }),
        formData,
      } as never;
      expect((await route(req)).status).toBe(413);
      mockCookieGet.mockReturnValue(undefined);
      expect((await route(req)).status).toBe(401);
      expect(formData).not.toHaveBeenCalled();
      expect(spy).not.toHaveBeenCalled();
    });
  }
});
