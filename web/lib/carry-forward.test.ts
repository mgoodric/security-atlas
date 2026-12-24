import { describe, expect, test } from "vitest";

import { leftBehindSummary } from "./carry-forward";

const left = (owners: number, risks: number, exceptions: number) => ({
  owners,
  risks,
  exceptions,
  carry_forward_path: "/v1/controls/old/carry-forward",
  versions: [],
});

describe("leftBehindSummary (#3254)", () => {
  test("nothing left says nothing", () => {
    expect(leftBehindSummary(left(0, 0, 0))).toBe("");
  });

  test("names only the kinds that stayed, singular and plural", () => {
    expect(leftBehindSummary(left(1, 2, 0))).toBe("1 owner link, 2 risk links");
    expect(leftBehindSummary(left(0, 0, 3))).toBe("3 exception links");
  });
});
