import { describe, expect, it } from "vitest";

import { removalGrantNotice } from "./grant-notice";

describe("removalGrantNotice", () => {
  it("says the grant ended", () => {
    expect(removalGrantNotice("ended")).toContain(
      "Removing the membership ended it",
    );
  });

  it("says the grant was kept on an account that could not sign in", () => {
    const notice = removalGrantNotice("held_no_sign_in");
    expect(notice).toContain("could not sign in");
    expect(notice).toContain("the grant kept");
  });

  it("says nothing when there was no grant", () => {
    expect(removalGrantNotice(undefined)).toBeNull();
  });
});
