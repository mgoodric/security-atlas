// #3257 — vitest coverage for GET /api/policies/[id]/pdf.

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { mockNextServer } from "../../../../../lib/test-utils/next-mocks";
import { TEST_BEARER_263 } from "../../../../../lib/test-utils/test-tokens";

vi.mock("next/server", () => mockNextServer());

const mockCookieGet = vi.fn();

vi.mock("next/headers", () => ({
  cookies: () =>
    Promise.resolve({
      get: mockCookieGet,
    }),
}));

import { GET } from "./route";

const POLICY_ID = "00000000-0000-0000-0000-000032570001";

function paramsFor(id: string): { params: Promise<{ id: string }> } {
  return { params: Promise.resolve({ id }) };
}

describe("GET /api/policies/[id]/pdf", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    mockCookieGet.mockReset();
    mockCookieGet.mockReturnValue({ value: TEST_BEARER_263 });
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  test("relays the PDF bytes and filename with the bearer", async () => {
    const pdf = new Uint8Array([0x25, 0x50, 0x44, 0x46, 0x2d, 0x00, 0xff]);
    const disposition = `inline; filename="policy-${POLICY_ID}.pdf"`;
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(pdf, {
        status: 200,
        headers: {
          "Content-Type": "application/pdf",
          "Content-Disposition": disposition,
        },
      }),
    );
    const res = await GET({} as Request, paramsFor(POLICY_ID));
    expect(res.status).toBe(200);
    expect(res.headers.get("Content-Type")).toBe("application/pdf");
    expect(res.headers.get("Content-Disposition")).toBe(disposition);
    expect(new Uint8Array(await res.arrayBuffer())).toEqual(pdf);
    const [url, init] = fetchSpy.mock.calls[0];
    expect(url).toBe(`http://atlas:8080/v1/policies/${POLICY_ID}/pdf`);
    expect(init?.headers).toEqual({
      Authorization: `Bearer ${TEST_BEARER_263}`,
    });
  });

  test("propagates upstream 503 render busy with its Retry-After", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify({ error: "PDF rendering busy" }), {
        status: 503,
        headers: { "Content-Type": "application/json", "Retry-After": "15" },
      }),
    );
    const res = await GET({} as Request, paramsFor(POLICY_ID));
    expect(res.status).toBe(503);
    expect(res.headers.get("Retry-After")).toBe("15");
    // The platform's 5xx body stays off the wire (#2757); the tab this link
    // opens says to try again (#3271).
    expect(await res.text()).toBe(
      "PDF export is busy. Wait a few seconds, then try again.",
    );
  });

  test("passes an upstream 409 chrome-absent refusal through", async () => {
    const refusal = {
      error:
        "PDF export is not enabled on this deployment: chrome is not installed",
      code: "feature_not_enabled",
    };
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify(refusal), {
        status: 409,
        headers: { "Content-Type": "application/json" },
      }),
    );
    const res = await GET({} as Request, paramsFor(POLICY_ID));
    expect(res.status).toBe(409);
    expect(await res.json()).toEqual(refusal);
  });

  test("answers 401 without a session and never calls the platform", async () => {
    mockCookieGet.mockReturnValue(undefined);
    const fetchSpy = vi.spyOn(globalThis, "fetch");
    const res = await GET({} as Request, paramsFor(POLICY_ID));
    expect(res.status).toBe(401);
    expect(fetchSpy).not.toHaveBeenCalled();
  });
});
