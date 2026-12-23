// #3271 — a refused PDF export tells the user to try again.

import { describe, expect, test } from "vitest";

import { PDF_BUSY_MESSAGE, pdfExportErrorMessage } from "./_shared";

const answer = (status: number, headers?: Record<string, string>) =>
  new Response(JSON.stringify({ error: "platform error" }), {
    status,
    statusText: "Nope",
    headers,
  });

describe("pdfExportErrorMessage", () => {
  test("says to try again on a 503 with Retry-After", async () => {
    const res = answer(503, { "Retry-After": "15" });
    expect(await pdfExportErrorMessage(res)).toBe(PDF_BUSY_MESSAGE);
  });

  test("keeps the status line on a 503 with no hint", async () => {
    expect(await pdfExportErrorMessage(answer(503))).toBe("503 Nope");
  });

  test("keeps the platform's refusal on a 4xx", async () => {
    expect(await pdfExportErrorMessage(answer(409))).toBe("platform error");
  });
});
