import { afterEach, describe, expect, test, vi } from "vitest";

import {
  DOWNLOAD_FAILED_MESSAGE,
  SIGNED_OUT_MESSAGE,
  fetchDownload,
} from "./download";
import { PDF_BUSY_MESSAGE } from "./_shared";

function answer(res: Response, redirectedTo?: string) {
  Object.defineProperty(res, "redirected", { value: !!redirectedTo });
  Object.defineProperty(res, "url", { value: redirectedTo ?? "" });
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(res));
}

const pdf = { headers: { "Content-Type": "application/pdf" } };
const html = { headers: { "Content-Type": "text/html" } };
const LOGIN = "http://web/login?from=%2Fapi%2Fx";

const download = () =>
  fetchDownload("/api/x", "application/pdf", { method: "POST" });

const signedOut = { status: 401, message: SIGNED_OUT_MESSAGE };
const failed = { message: DOWNLOAD_FAILED_MESSAGE };

describe("fetchDownload", () => {
  afterEach(() => vi.unstubAllGlobals());

  test("returns the file and passes the request through", async () => {
    answer(new Response("%PDF-1.4", pdf));
    expect(await (await download()).text()).toBe("%PDF-1.4");
    expect(fetch).toHaveBeenCalledWith("/api/x", { method: "POST" });
  });

  test.each([200, 405])(
    "a redirect to the sign-in page answering %i is signed out",
    async (status) => {
      answer(new Response("<html>", { status, ...html }), LOGIN);
      await expect(download()).rejects.toMatchObject(signedOut);
    },
  );

  test("a 401 says the session expired, not the upstream wording", async () => {
    answer(
      new Response('{"error":"invalid_token"}', {
        status: 401,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await expect(download()).rejects.toMatchObject(signedOut);
  });

  test("a busy PDF render says to try again", async () => {
    answer(
      new Response("{}", { status: 503, headers: { "Retry-After": "5" } }),
    );
    await expect(download()).rejects.toMatchObject({
      status: 503,
      message: PDF_BUSY_MESSAGE,
    });
  });

  test("another refusal keeps its status and message", async () => {
    answer(
      new Response('{"error":"not yours","code":"nope"}', {
        status: 403,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await expect(download()).rejects.toMatchObject({
      status: 403,
      message: "not yours",
    });
  });

  test("a refused non-PDF download keeps the platform's code", async () => {
    answer(
      new Response('{"error":"gone","code":"nope"}', {
        status: 404,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await expect(
      fetchDownload("/api/x", "application/json"),
    ).rejects.toMatchObject({ status: 404, code: "nope" });
  });

  test.each<[string, Response, string?]>([
    ["a 200 of another type", new Response("<html>", html)],
    [
      "a redirect that is not to sign-in",
      new Response("%PDF-1.4", pdf),
      "http://web/elsewhere",
    ],
    ["an empty 200", new Response("", pdf)],
    [
      "a body that breaks partway",
      new Response(
        new ReadableStream({
          start(c) {
            c.enqueue(new TextEncoder().encode("%PDF"));
            c.error(new TypeError("network error"));
          },
        }),
        pdf,
      ),
    ],
  ])("%s fails without claiming sign-out", async (_name, res, to) => {
    answer(res, to);
    const err = await download().catch((e: unknown) => e);
    expect(err).toMatchObject(failed);
    expect(err).not.toHaveProperty("status");
  });
});
