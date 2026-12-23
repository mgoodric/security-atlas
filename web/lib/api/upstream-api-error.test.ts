import { describe, expect, test } from "vitest";

import { upstreamAPIError } from "./_shared";

// #3210 — a refusal keeps the platform's message and stable code; a 5xx
// keeps neither.
describe("upstreamAPIError", () => {
  const res = (status: number, body: unknown) =>
    new Response(JSON.stringify(body), { status, statusText: "x" });

  test("carries the message and code of a 4xx", async () => {
    const err = await upstreamAPIError(
      res(403, { error: "no self-approval", code: "self_approval" }),
    );
    expect(err).toMatchObject({
      status: 403,
      message: "no self-approval",
      code: "self_approval",
    });
  });

  test("leaves code unset when the body has none", async () => {
    const err = await upstreamAPIError(res(403, { error: "approver only" }));
    expect(err.code).toBeUndefined();
  });

  test("drops a 5xx body", async () => {
    const err = await upstreamAPIError(
      res(500, { error: "sql: boom", code: "self_approval" }),
    );
    expect(err.message).toBe("500 x");
    expect(err.code).toBeUndefined();
  });
});
