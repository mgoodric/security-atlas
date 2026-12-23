// The invariants of web/next.config.ts that would only show up in a built
// image.

import { describe, expect, test } from "vitest";

import config from "./next.config";

describe("next.config", () => {
  // #2024: a rewrite destination is fixed when the image is built, so
  // forwarding to atlas lives in proxy.ts, which reads ATLAS_HTTP_URL on
  // each request.
  test("declares no rewrites", () => {
    expect(config.rewrites).toBeUndefined();
  });

  test("preserves output: 'standalone' (slice 037 invariant)", () => {
    expect(config.output).toBe("standalone");
  });
});
