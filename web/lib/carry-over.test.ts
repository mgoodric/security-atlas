import { describe, expect, test } from "vitest";

import type { CarryPlan, OverlayEdge } from "@/lib/api/framework-mapping";

import { chosen, defaultTicks } from "./carry-over";

const m = (id: string, release = "new") =>
  ({ id, scf_release: release }) as OverlayEdge;

const plan = (unchanged: OverlayEdge[], changed: OverlayEdge[] = []) =>
  ({
    unchanged,
    changed: [{ code: "A.2", mappings: changed }],
  }) as unknown as CarryPlan;

describe("carry-over ticks", () => {
  test("changed text and an older SCF release start unticked", () => {
    const p = plan([m("same"), m("older", "old")], [m("changed")]);
    expect([...defaultTicks(p, "new")]).toEqual(["same"]);
    // No current release: nothing to be older than.
    expect([...defaultTicks(p, null)]).toEqual(["same", "older"]);
  });

  test("a new answer keeps the choices and ticks nothing new", () => {
    const picked = defaultTicks(plan([m("a"), m("b")]), "new");
    picked.delete("b");
    // "a" is gone from the next answer and "c" has appeared.
    expect(chosen(plan([m("b"), m("c")]), picked)).toEqual([]);
    expect(chosen(plan([m("a"), m("b"), m("c")]), picked)).toEqual(["a"]);
  });
});
