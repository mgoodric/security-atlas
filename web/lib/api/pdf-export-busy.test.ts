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

  test.each([503, 504])("says to try again on a %i with no hint", async (s) => {
    expect(await pdfExportErrorMessage(answer(s))).toBe(PDF_BUSY_MESSAGE);
  });

  test("keeps the status line on any other 5xx", async () => {
    expect(await pdfExportErrorMessage(answer(500))).toBe("500 Nope");
  });

  test("keeps the platform's refusal on a 4xx", async () => {
    expect(await pdfExportErrorMessage(answer(409))).toBe("platform error");
  });
});
