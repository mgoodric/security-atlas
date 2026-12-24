import { afterEach, describe, expect, it, vi } from "vitest";

import { getSessionMe } from "./board";

// #3329: a tenant admin who is not a super-admin approves board sections.
describe("getSessionMe", () => {
  afterEach(() => vi.unstubAllGlobals());

  it.each([
    [{ is_admin: true }, true],
    [{ is_admin: false, roles: ["admin"] }, true],
    [{ is_admin: false, roles: ["grc_engineer"] }, false],
    [{ is_admin: false }, false],
  ])("%o gives is_tenant_admin %s", async (body, want) => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => Response.json(body)),
    );
    expect((await getSessionMe()).is_tenant_admin).toBe(want);
  });
});
