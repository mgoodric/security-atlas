import { afterEach, describe, expect, test, vi } from "vitest";

import { fetchOscalBundle } from "./audit-periods";

function answer(res: Response, redirected = false) {
  Object.defineProperty(res, "redirected", { value: redirected });
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(res));
}

const json = { headers: { "Content-Type": "application/json" } };

describe("fetchOscalBundle", () => {
  afterEach(() => vi.unstubAllGlobals());

  test("returns the bundle", async () => {
    answer(new Response('{"members":[]}', json));
    expect(await (await fetchOscalBundle("p")).text()).toBe('{"members":[]}');
  });

  test("a followed redirect to the login page is signed out, not a bundle", async () => {
    answer(
      new Response("<html>", { headers: { "Content-Type": "text/html" } }),
      true,
    );
    await expect(fetchOscalBundle("p")).rejects.toMatchObject({ status: 401 });
  });

  test("any redirect is refused, even one that answers JSON", async () => {
    answer(new Response("{}", json), true);
    await expect(fetchOscalBundle("p")).rejects.toMatchObject({ status: 401 });
  });

  test("a 200 that isn't JSON is refused", async () => {
    answer(
      new Response("<html>", { headers: { "Content-Type": "text/html" } }),
    );
    await expect(fetchOscalBundle("p")).rejects.toMatchObject({ status: 401 });
  });

  test("a refusal keeps its status and code", async () => {
    answer(
      new Response('{"error":"gone","code":"audit_period_not_found"}', {
        status: 404,
        ...json,
      }),
    );
    await expect(fetchOscalBundle("p")).rejects.toMatchObject({
      status: 404,
      code: "audit_period_not_found",
    });
  });
});
