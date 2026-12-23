import { describe, expect, test } from "vitest";

import type { AuditNote } from "@/lib/api/audit";
import { canRate, isFinding, isLowering } from "./findings-model";

const note: AuditNote = {
  id: "n",
  audit_period_id: "p",
  author_user_id: "u",
  scope_type: "finding",
  body: "b",
  visibility: "shared",
  created_at: "",
  updated_at: "",
};

describe("findings model (#3385)", () => {
  test("only a shared top-level note is a finding", () => {
    expect(isFinding(note)).toBe(true);
    expect(isFinding({ ...note, parent_note_id: "root" })).toBe(false);
    expect(isFinding({ ...note, visibility: "auditor_only" })).toBe(false);
  });

  test("a closed finding is rated only while unrated", () => {
    expect(canRate({})).toBe(true);
    expect(canRate({ severity: "P1" })).toBe(true);
    expect(canRate({ closed_at: "2026-02-05T00:00:00Z" })).toBe(true);
    expect(canRate({ severity: "P1", closed_at: "2026-02-05T00:00:00Z" })).toBe(
      false,
    );
  });

  test("lowering is a move away from P0 from an existing rating", () => {
    expect(isLowering("P0", "P2")).toBe(true);
    expect(isLowering("P2", "P0")).toBe(false);
    expect(isLowering("P1", "P1")).toBe(false);
    expect(isLowering(undefined, "P3")).toBe(false);
  });
});
