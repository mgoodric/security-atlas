import { describe, expect, test } from "vitest";

import { splitMappings, type OverlayEdge } from "./framework-mapping";

const edge = (id: string, anchor: string, release: string) =>
  ({ id, anchor_code: anchor, scf_release: release }) as OverlayEdge;

describe("splitMappings", () => {
  const edges = [
    edge("new-iac", "IAC-06", "2"),
    edge("old-iac", "IAC-06", "1"),
    edge("old-gov", "GOV-01", "1"),
  ];

  test("a carried original is a twin, not a stale mapping", () => {
    const got = splitMappings(edges, "2");
    expect(got.current.map((e) => e.id)).toEqual(["new-iac"]);
    expect(got.stale.map((e) => e.id)).toEqual(["old-gov"]);
    expect(got.twins(got.current[0]).map((e) => e.id)).toEqual(["old-iac"]);
  });

  test("with no current release every edge is current", () => {
    expect(splitMappings(edges, null).current).toHaveLength(3);
    expect(splitMappings(edges, null).stale).toHaveLength(0);
  });
});
