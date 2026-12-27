import { describe, expect, it } from "vitest";

import { endedGrantCause } from "./ended-grant-cause";

describe("endedGrantCause", () => {
  it("words each recorded cause", () => {
    expect(endedGrantCause("demoted")).toBe("Removed by a super admin");
    expect(endedGrantCause("membership_removed")).toBe(
      "Ended with a membership",
    );
    expect(endedGrantCause("account_reactivated")).toBe(
      "Ended when the account was reactivated",
    );
  });

  it("does not invent a cause", () => {
    expect(endedGrantCause(undefined)).toBe("Not recorded");
  });
});
