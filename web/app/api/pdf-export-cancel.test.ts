// #3281 — the three PDF export routes against a real upstream socket: a
// cancelled request cancels the upstream one, and a 503 or 504 is answered in
// our own words.

import { createServer, type RequestListener, type Server } from "node:http";
import type { AddressInfo } from "node:net";

import { afterEach, describe, expect, test, vi } from "vitest";

import { mockNextServer } from "../../lib/test-utils/next-mocks";
import { TEST_BEARER_263 } from "../../lib/test-utils/test-tokens";

vi.mock("next/server", () => mockNextServer());
vi.mock("next/headers", () => ({
  cookies: () => Promise.resolve({ get: () => ({ value: TEST_BEARER_263 }) }),
}));

import { GET as boardPackPDF } from "./board-packs/[id]/pdf/route";
import { GET as policyPDF } from "./policies/[id]/pdf/route";
import { POST as questionnairePDF } from "./questionnaires/[id]/export-pdf/route";

const ID = "00000000-0000-0000-0000-000032810001";
const ctx = () => ({ params: Promise.resolve({ id: ID }) });

const routes = [
  ["policy", "GET", (req: Request) => policyPDF(req, ctx())],
  ["board pack", "GET", (req: Request) => boardPackPDF(req, ctx())],
  [
    "questionnaire",
    "POST",
    (req: Request) =>
      questionnairePDF(req as Parameters<typeof questionnairePDF>[0], ctx()),
  ],
] as const;

let server: Server | undefined;

async function upstream(handler: RequestListener): Promise<void> {
  server = createServer(handler);
  await new Promise<void>((ok) => server!.listen(0, "127.0.0.1", ok));
  const { port } = server.address() as AddressInfo;
  process.env.ATLAS_HTTP_URL = `http://127.0.0.1:${port}`;
}

afterEach(() => {
  server?.closeAllConnections();
  server?.close();
  server = undefined;
});

describe.each(routes)("%s PDF export", (_name, method, call) => {
  test("cancelling the request cancels the upstream one", async () => {
    let arrived!: () => void;
    let closed!: () => void;
    const onArrive = new Promise<void>((ok) => (arrived = ok));
    const onClose = new Promise<void>((ok) => (closed = ok));
    // Never answers, as a render in progress does not.
    await upstream((_req, res) => {
      res.on("close", closed);
      arrived();
    });

    const tab = new AbortController();
    const answer = call(
      new Request("http://web.test/pdf", { method, signal: tab.signal }),
    );
    await onArrive;
    tab.abort();

    // Not thrown: Next logs a thrown abort as a route error.
    expect((await answer).status).toBe(499);
    // Times the test out if the upstream connection stays open.
    await onClose;
  });

  test("an upstream that drops the connection still throws", async () => {
    await upstream((req) => req.socket.destroy());

    await expect(
      call(new Request("http://web.test/pdf", { method })),
    ).rejects.toThrow(/fetch failed/);
  });

  test.each([
    [503, { "Retry-After": "15" }, "15"],
    [503, {}, null],
    [504, {}, null],
  ])("answers a %i with our own message", async (status, headers, retry) => {
    await upstream((_req, res) => {
      res.writeHead(status, headers);
      res.end("upstream internals");
    });

    const res = await call(new Request("http://web.test/pdf", { method }));

    expect(res.status).toBe(status);
    expect(res.headers.get("Retry-After")).toBe(retry);
    expect(await res.text()).toBe(
      "PDF export is busy. Wait a few seconds, then try again.",
    );
  });
});
