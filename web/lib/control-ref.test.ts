import { afterEach, describe, expect, test, vi } from "vitest";

import { resolveControlRef } from "./control-ref";

function respond(controls: object[], total = controls.length) {
  return vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
    new Response(JSON.stringify({ controls, total }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

describe("resolveControlRef (#3344)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  test("a UUID is used as typed, with no lookup", async () => {
    const spy = vi.spyOn(globalThis, "fetch");
    const id = "11111111-2222-3333-4444-555555555555";
    expect(await resolveControlRef(id)).toEqual({ kind: "one", id });
    expect(spy).not.toHaveBeenCalled();
  });

  test("an own ID that names one control resolves to it", async () => {
    const spy = respond([{ id: "c1" }]);
    expect(await resolveControlRef("ACME-21")).toEqual({
      kind: "one",
      id: "c1",
    });
    expect(String(spy.mock.calls[0]?.[0])).toBe(
      "/api/controls-list?include=state&ref=ACME-21&limit=20",
    );
  });

  test("an ID two controls share is not resolved to either", async () => {
    respond([{ id: "c1" }, { id: "c2" }]);
    const got = await resolveControlRef("ACME-21");
    expect(got.kind).toBe("many");
    expect(got.kind === "many" && got.matches.map((m) => m.id)).toEqual([
      "c1",
      "c2",
    ]);
  });

  test("a second match beyond the page is still not a single match", async () => {
    respond([{ id: "c1" }], 2);
    expect((await resolveControlRef("ACME-21")).kind).toBe("many");
  });

  test("no match", async () => {
    respond([]);
    expect(await resolveControlRef("ACME-99")).toEqual({ kind: "none" });
  });
});
