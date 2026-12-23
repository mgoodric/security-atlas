// #3263 — Evaluate now says that the evaluation timed out. The BFF replaces
// every 5xx body, so the words come from the client.

import { afterEach, describe, expect, test, vi } from "vitest";

import { UPSTREAM_5XX_BODY } from "./bff";
import { evaluateControl } from "./control-actions";

afterEach(() => vi.unstubAllGlobals());

function answer(status: number, body: string) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(body, { status })),
  );
}

describe("evaluateControl", () => {
  test("a 504 reads as a timeout", async () => {
    answer(504, UPSTREAM_5XX_BODY);
    await expect(evaluateControl("c1")).rejects.toThrow("evaluation timed out");
  });

  test("another 5xx stays generic", async () => {
    answer(500, UPSTREAM_5XX_BODY);
    await expect(evaluateControl("c1")).rejects.toThrow("Evaluation failed");
  });
});
