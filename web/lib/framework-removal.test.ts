// #3327 — the wording of a removal confirmation and of what blocks it.

import { describe, expect, test } from "vitest";

import { goesWith, describeUse } from "./framework-removal";

const base = {
  framework: "House Rules",
  confirm: "House Rules",
  digest: "d",
  whole_framework: true,
  versions: ["1", "2"],
  requirements: 3,
  retired_mappings: 0,
  targets: 0,
  uses: [],
};

describe("framework removal wording", () => {
  test("names the framework and everything that goes with it", () => {
    expect(goesWith({ ...base, retired_mappings: 1, targets: 2 })).toEqual([
      "House Rules, with its versions 1, 2",
      "3 requirements",
      "1 retired mapping, with any remap history",
      "2 posture targets",
    ]);
  });

  test("one version does not say the framework goes", () => {
    expect(
      goesWith({
        ...base,
        whole_framework: false,
        versions: ["2"],
        requirements: 1,
      }),
    ).toEqual(["version 2", "1 requirement"]);
  });

  test("counts each kind of use", () => {
    expect(describeUse("audit_periods", 1)).toBe("1 audit period");
    expect(describeUse("controls", 4)).toBe("4 controls");
  });
});
