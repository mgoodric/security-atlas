// #1802 — vitest coverage for the overlay BFF routes: the audited-under
// read and its CSV export forward the bearer and only the framework
// filter; the overlay POST forwards an allow-listed body and passes the
// platform's refusals through.

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { mockNextServer } from "../../../lib/test-utils/next-mocks";
import { TEST_BEARER_DEFAULT } from "../../../lib/test-utils/test-tokens";

vi.mock("next/server", () => mockNextServer());

const mockCookieGet = vi.fn();

vi.mock("next/headers", () => ({
  cookies: () => Promise.resolve({ get: mockCookieGet }),
}));

import { GET as exportReport } from "./audited-under/export/route";
import { GET as getReport } from "./audited-under/route";
import { POST as retireEdge } from "./[id]/retire/route";
import { GET as carryPlan, POST as carry } from "./carry-over/route";
import { POST as importFile } from "./import/route";
import { POST as addEdge, GET as listEdges } from "./route";

function upstream(status: number, body: string, headers = {}) {
  return vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
    new Response(body, {
      status,
      headers: { "Content-Type": "application/json", ...headers },
    }),
  );
}

function call(spy: ReturnType<typeof upstream>) {
  const [url, init] = spy.mock.calls[0] ?? [];
  return { url: String(url), init: init as RequestInit };
}

function jsonReq(body: string) {
  return { json: async () => JSON.parse(body) } as never;
}

describe("mapping overlay BFF routes", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    mockCookieGet.mockReset();
    mockCookieGet.mockReturnValue({ value: TEST_BEARER_DEFAULT });
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });
  afterEach(() => vi.restoreAllMocks());

  test("401 without a bearer cookie", async () => {
    mockCookieGet.mockReturnValue(undefined);
    const req = new Request("http://t/");
    expect((await getReport(req)).status).toBe(401);
    expect((await exportReport(req)).status).toBe(401);
    expect((await addEdge(jsonReq("{}"))).status).toBe(401);
  });

  test("the carry-over plan forwards only the two versions", async () => {
    const spy = upstream(200, '{"carry_over":null}');
    const res = await carryPlan(new Request("http://t/?to=v2&from=v1&evil=1"));
    expect(res.status).toBe(200);
    expect(call(spy).url).toBe(
      "http://atlas:8080/v1/mapping-overlays/carry-over?to=v2&from=v1",
    );
    expect((await carryPlan(new Request("http://t/"))).status).toBe(400);
  });

  test("carry-over forwards the chosen ids and passes a refusal through", async () => {
    const spy = upstream(
      409,
      '{"error":"changed","code":"carry_over_changed"}',
    );
    const res = await carry(
      jsonReq(
        '{"from":"a","to":"b","digest":"d","mapping_ids":["m"],"tenant_id":"x"}',
      ),
    );
    expect(res.status).toBe(409);
    const { url, init } = call(spy);
    expect(url).toBe("http://atlas:8080/v1/mapping-overlays/carry-over");
    expect(JSON.parse(String(init.body))).toEqual({
      from: "a",
      to: "b",
      digest: "d",
      mapping_ids: ["m"],
    });
  });

  test("the report forwards only the framework filter, uncached", async () => {
    const spy = upstream(200, JSON.stringify({ rows: [], count: 0 }));
    const res = await getReport(
      new Request("http://t/?framework=soc2&x=1&framework=iso"),
    );
    expect(res.status).toBe(200);
    expect(res.headers.get("Cache-Control")).toBe("no-store");
    const { url, init } = call(spy);
    expect(url).toBe(
      "http://atlas:8080/v1/mapping-overlays/audited-under?framework=soc2",
    );
    expect((init.headers as Record<string, string>).Authorization).toBe(
      `Bearer ${TEST_BEARER_DEFAULT}`,
    );
    expect(init.cache).toBe("no-store");
  });

  test("the report sends no query without a filter", async () => {
    const spy = upstream(200, JSON.stringify({ rows: [], count: 0 }));
    await getReport(new Request("http://t/"));
    expect(call(spy).url).toBe(
      "http://atlas:8080/v1/mapping-overlays/audited-under",
    );
  });

  test("the export streams the CSV with the platform's filename", async () => {
    const spy = upstream(200, "control_id,framework\n", {
      "Content-Type": "text/csv; charset=utf-8",
      "Content-Disposition": 'attachment; filename="audited-under.csv"',
    });
    const res = await exportReport(new Request("http://t/?framework=nist-csf"));
    expect(res.status).toBe(200);
    expect(res.headers.get("content-type")).toBe("text/csv; charset=utf-8");
    expect(res.headers.get("content-disposition")).toBe(
      'attachment; filename="audited-under.csv"',
    );
    expect(await res.text()).toBe("control_id,framework\n");
    expect(call(spy).url).toBe(
      "http://atlas:8080/v1/mapping-overlays/audited-under/export?framework=nist-csf",
    );
  });

  test("the export passes the truncation and unresolved-reference headers through (#2324)", async () => {
    upstream(200, "control_id,framework\n", {
      "Content-Type": "text/csv; charset=utf-8",
      "X-Atlas-Truncated": "true",
      "X-Atlas-Unresolved-References": "3",
      "X-Not-Forwarded": "x",
    });
    const res = await exportReport(new Request("http://t/"));
    expect(res.headers.get("x-atlas-truncated")).toBe("true");
    expect(res.headers.get("x-atlas-unresolved-references")).toBe("3");
    expect(res.headers.get("x-not-forwarded")).toBeNull();
  });

  test("a framework that is not a slug is refused before calling upstream", async () => {
    const spy = vi.spyOn(globalThis, "fetch");
    for (const bad of ["a%26b", "..%2Fx", "soc2%3Fx%3D1", "a%20b"]) {
      const req = new Request(`http://t/?framework=${bad}`);
      expect((await getReport(req)).status).toBe(400);
      expect((await exportReport(req)).status).toBe(400);
    }
    expect(spy).not.toHaveBeenCalled();
  });

  test("an export 5xx keeps its status, its body is masked (#2757)", async () => {
    upstream(500, JSON.stringify({ error: "boom" }));
    const res = await exportReport(new Request("http://t/"));
    expect(res.status).toBe(500);
    expect(await res.json()).toEqual({ error: "platform error" });
  });

  test("the overlay POST forwards only the overlay fields", async () => {
    const spy = upstream(201, JSON.stringify({ overlay_edge: {} }));
    const res = await addEdge(
      jsonReq(
        JSON.stringify({
          framework: "soc2",
          framework_version: "2017",
          requirement_code: "CC6.1",
          scf_release: "2026.3",
          anchor_code: "IAC-06",
          relationship_type: "intersects_with",
          strength: 0.5,
          rationale: "Audit relied on it",
          source_ref: "FY25 report s4",
          tenant_id: "00000000-0000-4000-8000-000000000001",
          created_by: "someone",
        }),
      ),
    );
    expect(res.status).toBe(201);
    const { url, init } = call(spy);
    expect(url).toBe("http://atlas:8080/v1/mapping-overlays");
    expect(init.method).toBe("POST");
    expect(JSON.parse(String(init.body))).toEqual({
      framework: "soc2",
      framework_version: "2017",
      requirement_code: "CC6.1",
      scf_release: "2026.3",
      anchor_code: "IAC-06",
      relationship_type: "intersects_with",
      strength: 0.5,
      rationale: "Audit relied on it",
      source_ref: "FY25 report s4",
    });
  });

  test("the overlay POST refuses a non-object body before calling upstream", async () => {
    const spy = vi.spyOn(globalThis, "fetch");
    expect((await addEdge(jsonReq("[1]"))).status).toBe(400);
    expect(spy).not.toHaveBeenCalled();
  });

  test("a platform refusal passes through", async () => {
    upstream(403, JSON.stringify({ error: "forbidden" }));
    const res = await addEdge(jsonReq(JSON.stringify({ framework: "x" })));
    expect(res.status).toBe(403);
    expect(await res.json()).toEqual({ error: "forbidden" });
  });
});

// #3220 — the list, retire and file-import routes.
describe("mapping overlay BFF routes for a framework page", () => {
  const ID = "6f1f5a4e-1111-4222-8333-944455556666";
  beforeEach(() => {
    vi.restoreAllMocks();
    mockCookieGet.mockReset();
    mockCookieGet.mockReturnValue({ value: TEST_BEARER_DEFAULT });
    process.env.ATLAS_HTTP_URL = "http://atlas:8080";
  });
  afterEach(() => vi.restoreAllMocks());

  function retireReq(id: string, body: string) {
    return retireEdge(jsonReq(body), { params: Promise.resolve({ id }) });
  }

  // The upload gate needs a declared length, which a hand-built Request
  // does not set on its own.
  async function upload(name: string, text: string) {
    const form = new FormData();
    form.set("file", new File([text], name));
    const encoded = new Response(form);
    const body = await encoded.arrayBuffer();
    return new Request("http://t/", {
      method: "POST",
      headers: {
        "content-type": encoded.headers.get("content-type")!,
        "content-length": String(body.byteLength),
      },
      body,
    }) as never;
  }

  test("the list asks for one requirement's active edges", async () => {
    const spy = upstream(200, JSON.stringify({ overlay_edges: [] }));
    const res = await listEdges(
      new Request("http://t/?framework=house&requirement=A.1&status=retired"),
    );
    expect(res.status).toBe(200);
    expect(call(spy).url).toBe(
      "http://atlas:8080/v1/mapping-overlays?framework=house&requirement=A.1&status=active",
    );
  });

  test("the list refuses a missing filter", async () => {
    const res = await listEdges(new Request("http://t/?framework=house"));
    expect(res.status).toBe(400);
  });

  test.each([
    ["a name of 200 characters", `org-${"a".repeat(200)}`],
    ["a non-ASCII name", "org-exigences-de-sécurité"],
    ["200 non-ASCII characters", `org-${"é".repeat(200)}`],
  ])("the list accepts the slug of %s", async (_, slug) => {
    const spy = upstream(200, JSON.stringify({ overlay_edges: [] }));
    const qs = new URLSearchParams({ framework: slug, requirement: "A.1" });
    const res = await listEdges(new Request(`http://t/?${qs}`));
    expect(res.status).toBe(200);
    expect(new URL(call(spy).url).searchParams.get("framework")).toBe(slug);
  });

  test.each([`org-${"a".repeat(200)}`, "org-exigences-de-sécurité"])(
    "the report and its export accept the uploaded slug %s",
    async (slug) => {
      const qs = new URLSearchParams({ framework: slug });
      for (const route of [getReport, exportReport]) {
        const spy = upstream(200, "{}");
        expect((await route(new Request(`http://t/?${qs}`))).status).toBe(200);
        expect(new URL(call(spy).url).searchParams.get("framework")).toBe(slug);
        vi.restoreAllMocks();
      }
    },
  );

  test("the list refuses a slug longer than any framework has", async () => {
    const res = await listEdges(
      new Request(`http://t/?framework=${"a".repeat(205)}&requirement=A.1`),
    );
    expect(res.status).toBe(400);
  });

  test("retire forwards only the reason and passes a refusal on", async () => {
    const spy = upstream(409, JSON.stringify({ error: "already retired" }));
    const res = await retireReq(ID, '{"reason":"wrong","extra":1}');
    expect(res.status).toBe(409);
    expect(await res.json()).toEqual({ error: "already retired" });
    const { url, init } = call(spy);
    expect(url).toBe(`http://atlas:8080/v1/mapping-overlays/${ID}/retire`);
    expect(JSON.parse(init.body as string)).toEqual({ reason: "wrong" });
  });

  test("retire refuses an id that is not a UUID", async () => {
    const spy = vi.spyOn(globalThis, "fetch");
    expect((await retireReq("../x", "{}")).status).toBe(400);
    expect(spy).not.toHaveBeenCalled();
  });

  test.each([
    ["m.csv", "csv", "text/csv"],
    ["m.yml", "yaml", "application/yaml"],
  ])("import sends %s as the body", async (name, format, type) => {
    const spy = upstream(422, JSON.stringify({ written: false, rejected: [] }));
    const res = await importFile(await upload(name, "a,b"));
    expect(res.status).toBe(422);
    expect(await res.json()).toEqual({ written: false, rejected: [] });
    const { url, init } = call(spy);
    expect(url).toBe(
      `http://atlas:8080/v1/mapping-overlays/import?format=${format}`,
    );
    expect((init.headers as Record<string, string>)["Content-Type"]).toBe(type);
    expect(new TextDecoder().decode(init.body as ArrayBuffer)).toBe("a,b");
  });

  test("import refuses a request without a file", async () => {
    const res = await importFile(
      new Request("http://t/", {
        method: "POST",
        headers: { "content-length": "1" },
        body: "x",
      }) as never,
    );
    expect(res.status).toBe(400);
  });
});
