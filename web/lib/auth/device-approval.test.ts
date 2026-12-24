// #3232 — the device approval forwarder refuses other sites, forwards only
// the user_code, and the page trusts only the platform's acknowledgement.

import { beforeEach, describe, expect, test, vi } from "vitest";

const forwardJSON = vi.hoisted(() =>
  vi.fn(async () => new Response("{}", { status: 200 })),
);
vi.mock("@/lib/api/bff", () => ({ forwardJSON }));
vi.mock("next/server", () => ({
  NextResponse: {
    json: (body: unknown, init?: ResponseInit) => Response.json(body, init),
  },
}));

import { forwardDeviceDecision, isSameOrigin } from "./device-approval";
import {
  decisionErrorMessage,
  deviceSignInURL,
  isDecisionRecorded,
} from "./device-decision";

const HOST = "atlas.example.test:3000";

function request(headers: Record<string, string>, body: unknown) {
  return new Request("http://bind.invalid/api/oauth/device/approve", {
    method: "POST",
    headers,
    body: JSON.stringify(body),
  });
}

describe("isSameOrigin", () => {
  test.each<[string, Record<string, string>, boolean]>([
    ["Sec-Fetch same-origin", { "sec-fetch-site": "same-origin" }, true],
    ["Sec-Fetch same-site", { "sec-fetch-site": "same-site" }, false],
    ["Sec-Fetch cross-site", { "sec-fetch-site": "cross-site" }, false],
    [
      "Sec-Fetch wins over a matching Origin",
      { "sec-fetch-site": "cross-site", origin: `http://${HOST}`, host: HOST },
      false,
    ],
    ["Origin matches Host", { origin: `http://${HOST}`, host: HOST }, true],
    [
      "Origin matches X-Forwarded-Host",
      {
        origin: "https://grc.example.test",
        host: "web:3000",
        "x-forwarded-host": "grc.example.test",
      },
      true,
    ],
    [
      "another port",
      { origin: "http://atlas.example.test:4000", host: HOST },
      false,
    ],
    [
      "another site",
      { origin: "https://evil.example.test", host: HOST },
      false,
    ],
    ["opaque origin", { origin: "null", host: HOST }, false],
    ["no Origin", { host: HOST }, false],
  ])("%s", (_name, headers, want) => {
    expect(isSameOrigin(new Headers(headers))).toBe(want);
  });
});

describe("forwardDeviceDecision", () => {
  beforeEach(() => forwardJSON.mockClear());

  const same = { "sec-fetch-site": "same-origin" };

  test("refuses another site without calling the platform", async () => {
    const res = await forwardDeviceDecision(
      request({ "sec-fetch-site": "cross-site" }, { user_code: "ABCD-EFGH" }),
      "approve",
    );
    expect(res.status).toBe(403);
    expect(forwardJSON).not.toHaveBeenCalled();
  });

  test.each(["approve", "deny"] as const)(
    "%s forwards only the user_code to its own path",
    async (action) => {
      await forwardDeviceDecision(
        request(same, { user_code: "ABCD-EFGH", extra: "x" }),
        action,
      );
      expect(forwardJSON).toHaveBeenCalledWith(
        `/oauth/device_authorization/${action}`,
        { method: "POST", jsonBody: { user_code: "ABCD-EFGH" } },
      );
    },
  );

  test("answers 400 without a user_code", async () => {
    const res = await forwardDeviceDecision(request(same, {}), "approve");
    expect(res.status).toBe(400);
    expect(forwardJSON).not.toHaveBeenCalled();
  });
});

describe("page helpers", () => {
  test("sign-in link keeps the code", () => {
    const url = new URL(deviceSignInURL("ABCD-EFGH"), "http://x.invalid");
    expect(url.pathname).toBe("/login");
    expect(url.searchParams.get("from")).toBe(
      "/oauth/device?user_code=ABCD-EFGH",
    );
  });

  test("only the platform's acknowledgement counts", () => {
    expect(isDecisionRecorded("approve", { status: "approved" })).toBe(true);
    expect(isDecisionRecorded("deny", { status: "denied" })).toBe(true);
    expect(isDecisionRecorded("approve", { status: "denied" })).toBe(false);
    expect(isDecisionRecorded("approve", null)).toBe(false);
  });
});

describe("decisionErrorMessage", () => {
  test.each<[number, unknown, string]>([
    [400, { error: "expired_token" }, "This code has expired."],
    [400, { error: "invalid_grant" }, "already been used or denied"],
    [403, { error: "access_denied" }, "sign in again"],
    [404, { error: "invalid_request" }, "not found or has already been used"],
    [500, { error: "server_error" }, "failed (HTTP 500)"],
    [502, null, "failed (HTTP 502)"],
  ])("%i %o", (status, body, want) => {
    const message = decisionErrorMessage(status, body);
    expect(message).toContain(want);
    expect(message).not.toMatch(/[{}_]/);
  });
});
