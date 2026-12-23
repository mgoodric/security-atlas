import { afterEach, describe, expect, test, vi } from "vitest";

import {
  assignPeriodAuditor,
  fetchAuditPeriod,
  fetchOscalBundle,
  fetchPeriodAuditors,
  fetchPeriodControlState,
  freezeAuditPeriod,
  removePeriodAuditor,
} from "./audit-periods";

function answer(res: Response, redirectedTo?: string) {
  Object.defineProperty(res, "redirected", { value: !!redirectedTo });
  Object.defineProperty(res, "url", { value: redirectedTo ?? "" });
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
      "http://web/login",
    );
    await expect(fetchOscalBundle("p")).rejects.toMatchObject({ status: 401 });
  });

  test("a 200 that isn't JSON is refused without claiming sign-out", async () => {
    answer(
      new Response("<html>", { headers: { "Content-Type": "text/html" } }),
    );
    const err = await fetchOscalBundle("p").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(Error);
    expect(err).not.toHaveProperty("status");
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

describe("the period page's calls", () => {
  afterEach(() => vi.unstubAllGlobals());

  test.each<[string, () => Promise<unknown>]>([
    ["read", () => fetchAuditPeriod("p")],
    ["freeze", () => freezeAuditPeriod("p")],
    ["control state", () => fetchPeriodControlState("p", "c")],
    ["auditors", () => fetchPeriodAuditors("p")],
    ["assign", () => assignPeriodAuditor("p", "u")],
    ["remove", () => removePeriodAuditor("p", "u")],
  ])("%s resolves on a 200 and throws the refusal", async (_name, call) => {
    answer(new Response("{}", json));
    await expect(call()).resolves.not.toThrow();
    answer(new Response('{"error":"no","code":"c"}', { status: 409, ...json }));
    await expect(call()).rejects.toMatchObject({ status: 409, code: "c" });
  });
});
