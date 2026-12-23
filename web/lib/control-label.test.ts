// #3216 — how a control is named: own ID first, SCF code second.

import { describe, expect, it } from "vitest";

import {
  controlDisplayId,
  controlLabel,
  controlSecondaryId,
  ownControlLabel,
} from "./control-label";
import { controlOptions, matchesQuery } from "./entity-picker";

const base = {
  control_family: "IAC",
  lifecycle_state: "active",
  title: "Access review",
};
const ownAnchored = {
  ...base,
  id: "1",
  bundle_id: "b1",
  scf_id: "IAC-04",
  org_control_id: "ACME-01",
};
const ownUnanchored = {
  ...base,
  id: "2",
  bundle_id: "b2",
  scf_id: "",
  org_control_id: "ACME-02",
};
const noOwn = { ...base, id: "3", bundle_id: "b3", scf_id: "MON-04" };

describe("control naming", () => {
  it("puts the own ID first and the SCF code second", () => {
    expect(controlDisplayId(ownAnchored)).toBe("ACME-01");
    expect(controlSecondaryId(ownAnchored)).toBe("IAC-04");
    expect(controlLabel(ownAnchored)).toBe("ACME-01 Access review");
    expect(ownControlLabel(ownAnchored)).toBe("ACME-01 Access review");
  });

  it("names an unanchored control by its own ID", () => {
    expect(controlDisplayId(ownUnanchored)).toBe("ACME-02");
    expect(controlSecondaryId(ownUnanchored)).toBe("");
    expect(controlLabel(ownUnanchored)).toBe("ACME-02 Access review");
  });

  it("leaves a control with no own ID as before", () => {
    expect(controlDisplayId(noOwn)).toBe("MON-04");
    expect(controlSecondaryId(noOwn)).toBe("");
    expect(controlLabel(noOwn)).toBe("MON-04 Access review");
    expect(ownControlLabel(noOwn)).toBeNull();
    expect(controlLabel({ title: "Bare", scf_id: "" })).toBe("Bare");
  });
});

describe("control picker options", () => {
  const [anchored, unanchored, plain] = controlOptions([
    ownAnchored,
    ownUnanchored,
    noOwn,
  ]);

  it("leads with the own ID, keeps the SCF code as the hint", () => {
    expect(anchored.label).toBe("ACME-01 Access review");
    expect(anchored.hint).toBe("IAC-04 · IAC");
    expect(anchored.title).toBe("Access review");
    expect(unanchored.label).toBe("ACME-02 Access review");
    expect(unanchored.hint).toBe("IAC");
    expect(matchesQuery(unanchored, "acme-02")).toBe(true);
  });

  it("is unchanged for a control with no own ID", () => {
    expect(plain.label).toBe("Access review");
    expect(plain.hint).toBe("MON-04 · IAC");
    expect(plain).not.toHaveProperty("title");
  });
});
