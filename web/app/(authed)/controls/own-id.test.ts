// #3216 — the Controls list row carries the own ID, and the own-ID lookup
// reaches the platform as `?ref=`; the evidence control filter leads with
// the own ID.

import { describe, expect, it } from "vitest";

import type { AnchorWithState } from "@/lib/api/anchors";
import type { TenantControl } from "@/lib/api/controls-list";
import { mappedFields, type BatchRow } from "@/lib/api/risk-imports";
import { buildControlOptions } from "../evidence/filters";
import { DEFAULT_FILTERS } from "./filters";
import { myControlsQuery } from "./server-query";
import { rowsFromControls } from "./view";

const control = {
  control_family: "IAC",
  lifecycle_state: "active",
  bundle_id: "b",
  title: "Access review",
  scf_anchor_id: null,
  state: null,
  frameworks: [],
};

describe("own control ID on the list", () => {
  it("carries the own ID on the row only when there is one", () => {
    const rows = rowsFromControls([
      { ...control, id: "1", scf_id: "IAC-04", org_control_id: "ACME-01" },
      { ...control, id: "2", scf_id: "", org_control_id: "ACME-02" },
      { ...control, id: "3", scf_id: "MON-04" },
    ]);
    expect(rows.map((r) => [r.orgControlId, r.anchor.scf_id])).toEqual([
      ["ACME-01", "IAC-04"],
      ["ACME-02", ""],
      [undefined, "MON-04"],
    ]);
  });

  it("sends the ID lookup as ref", () => {
    expect(
      myControlsQuery({ ...DEFAULT_FILTERS, ref: "ACME-01" }, 1, 50).ref,
    ).toBe("ACME-01");
    expect(myControlsQuery(DEFAULT_FILTERS, 1, 50).ref).toBeUndefined();
  });
});

describe("evidence control filter", () => {
  const anchor = {
    id: "a",
    family: "IAC",
    name: "Anchor name",
    description: "",
    state: null,
    frameworks: [],
  };

  it("leads with the own ID and leaves other options as before", () => {
    const options = buildControlOptions(
      [
        { ...anchor, scf_id: "IAC-04", control_id: "1" },
        { ...anchor, scf_id: "MON-04", control_id: "3" },
      ],
      [
        {
          ...control,
          id: "1",
          scf_id: "IAC-04",
          org_control_id: "ACME-01",
        },
        { ...control, id: "3", scf_id: "MON-04" },
      ],
    );
    expect(options.slice(1).map((o) => o.label)).toEqual([
      "ACME-01 · Access review",
      "MON-04 · Anchor name",
    ]);
  });
});

// #3216 — the evidence filter and the risk import review name by own ID.
describe("own ID outside the controls list", () => {
  const controls = [
    { id: "c-1", title: "Unanchored", org_control_id: "ACME-01" },
    { id: "c-2", title: "Anchored plain" },
  ] as unknown as TenantControl[];

  it("offers an unanchored control with an own ID, sorted by ID shown", () => {
    const anchors = [
      { control_id: "c-2", scf_id: "MON-04", name: "Monitoring" },
    ] as unknown as AnchorWithState[];
    expect(buildControlOptions(anchors, controls).slice(1)).toEqual([
      { value: "c-1", label: "ACME-01 · Unanchored" },
      { value: "c-2", label: "MON-04 · Monitoring" },
    ]);
  });

  it("lists a risk import row's linked controls by own ID", () => {
    const row = {
      title: "r",
      linked_control_ids: ["c-1", "c-2"],
    } as unknown as BatchRow;
    expect(mappedFields(row, controls)).toContainEqual([
      "Linked controls",
      "ACME-01 Unanchored, c-2",
    ]);
  });
});
