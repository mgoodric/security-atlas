// Slice 457 — unit coverage for the OSCAL signed-export download surface
// constants (supersedes the slice-217 future-state disclosure test).
//
// Pure tests for the constants, the file name and the failure messages in
// `./oscal-export`. The DOM contract (both pages export, save the file and
// show the failure) is covered by `web/e2e/oscal-export-e2e.spec.ts` and
// `web/e2e/audit-period-detail.spec.ts`.
//
// Test environment is node-env, no JSX (per `web/vitest.config.ts`).

import { describe, expect, it, test } from "vitest";

import { APIError } from "@/lib/api/base";

import {
  isOscalBridgeUnavailable,
  OSCAL_EXPORT_DOWNLOAD_LABEL,
  OSCAL_EXPORT_DOWNLOAD_TESTID,
  OSCAL_EXPORT_TOOLBAR_NOTE,
  OSCAL_EXPORT_TOOLBAR_TESTID,
  OSCAL_SWITCHED_OFF_MESSAGE,
  OSCAL_UNAVAILABLE_MESSAGE,
  oscalExportDownloadFilename,
  oscalExportErrorMessage,
  PERIOD_NOT_FOUND_CODE,
} from "./oscal-export";

describe("OSCAL export download surface (slice 457)", () => {
  it("exposes stable data-testid tokens", () => {
    expect(OSCAL_EXPORT_DOWNLOAD_TESTID).toBe("audits-oscal-export-download");
    expect(OSCAL_EXPORT_TOOLBAR_TESTID).toBe("audits-oscal-export-toolbar");
  });

  it("download label is the working action verb (no longer a coming-soon disclosure)", () => {
    // Slice 217 migrated: the label is now an action, and must NOT frame
    // the capability as future/broken (the honesty property migrates to
    // the live affordance — AC-5).
    expect(OSCAL_EXPORT_DOWNLOAD_LABEL).toBe("Export OSCAL bundle");
    const lc = OSCAL_EXPORT_DOWNLOAD_LABEL.toLowerCase();
    expect(lc).not.toMatch(/coming/);
    expect(lc).not.toMatch(/future/);
    expect(lc).not.toMatch(/disabled/);
  });

  it("toolbar note describes the live capability and names the frozen-period home", () => {
    expect(OSCAL_EXPORT_TOOLBAR_NOTE.length).toBeGreaterThan(0);
    expect(OSCAL_EXPORT_TOOLBAR_NOTE.toLowerCase()).toMatch(/frozen period/);
    // Honesty discipline: no failure-framing, no placeholder slice number.
    const lc = OSCAL_EXPORT_TOOLBAR_NOTE.toLowerCase();
    expect(lc).not.toMatch(/coming/);
    expect(lc).not.toMatch(/unavailable/);
    expect(OSCAL_EXPORT_TOOLBAR_NOTE).not.toMatch(/#\d+/);
    expect(lc).not.toMatch(/slice \d+/);
  });

  // The saved file's name MIRRORS the Go-side downloadFilename/frozenDate.
  describe("oscalExportDownloadFilename", () => {
    const PID = "00000000-0000-0000-0000-0000000457bb";

    it("RFC-3339 frozen_at -> oscal-bundle-<id>-<YYYY-MM-DD>.json", () => {
      expect(oscalExportDownloadFilename(PID, "2026-03-31T00:00:00Z")).toBe(
        `oscal-bundle-${PID}-2026-03-31.json`,
      );
    });

    it("date-only frozen_at -> date segment present", () => {
      expect(oscalExportDownloadFilename(PID, "2026-03-31")).toBe(
        `oscal-bundle-${PID}-2026-03-31.json`,
      );
    });

    it("null/undefined/empty frozen_at -> date omitted, never guessed", () => {
      expect(oscalExportDownloadFilename(PID, null)).toBe(
        `oscal-bundle-${PID}.json`,
      );
      expect(oscalExportDownloadFilename(PID, undefined)).toBe(
        `oscal-bundle-${PID}.json`,
      );
      expect(oscalExportDownloadFilename(PID, "")).toBe(
        `oscal-bundle-${PID}.json`,
      );
    });

    it("malformed frozen_at (too short / wrong separators) -> date omitted", () => {
      expect(oscalExportDownloadFilename(PID, "2026-03")).toBe(
        `oscal-bundle-${PID}.json`,
      );
      expect(oscalExportDownloadFilename(PID, "2026/03/31T00:00")).toBe(
        `oscal-bundle-${PID}.json`,
      );
    });

    it("hyphens-OK but stray time char in the 10-char window -> date omitted", () => {
      // Passes the position-4/7 hyphen check but the leading 10 chars
      // carry a `T` (a malformed short date like "2026-03-3T...") — the
      // ` :TZ` guard rejects it rather than emitting a half-date.
      expect(oscalExportDownloadFilename(PID, "2026-03-3T12:00:00Z")).toBe(
        `oscal-bundle-${PID}.json`,
      );
    });

    it("always ends in .json (never the browser's sniffed .txt fallback)", () => {
      expect(oscalExportDownloadFilename(PID, "2026-03-31T00:00:00Z")).toMatch(
        /\.json$/,
      );
      expect(oscalExportDownloadFilename(PID, null)).toMatch(/\.json$/);
    });
  });
});

describe("isOscalBridgeUnavailable", () => {
  test("a bare 404 means the export route is not mounted", () => {
    expect(isOscalBridgeUnavailable(new APIError(404, "404 Not Found"))).toBe(
      true,
    );
  });
  test("the period's own 404 is not the bridge", () => {
    expect(
      isOscalBridgeUnavailable(
        new APIError(404, "audit period not found", PERIOD_NOT_FOUND_CODE),
      ),
    ).toBe(false);
  });
  test("the period 404 is matched on its code, not its message (#2312)", () => {
    expect(
      isOscalBridgeUnavailable(
        new APIError(404, "no such period", PERIOD_NOT_FOUND_CODE),
      ),
    ).toBe(false);
    expect(
      isOscalBridgeUnavailable(new APIError(404, "audit period not found")),
    ).toBe(true);
  });
  test("502 reads as the bridge being down", () => {
    expect(isOscalBridgeUnavailable(new APIError(502, "x"))).toBe(true);
  });
  test("a switched-off export is not the bridge", () => {
    const err = new APIError(404, "feature disabled");
    expect(isOscalBridgeUnavailable(err)).toBe(false);
    expect(oscalExportErrorMessage(err)).toBe(OSCAL_SWITCHED_OFF_MESSAGE);
  });
  test("an unreachable database is not the bridge", () => {
    const err = new APIError(503, "503 Service Unavailable");
    expect(isOscalBridgeUnavailable(err)).toBe(false);
    expect(oscalExportErrorMessage(err)).toMatch(/temporarily unavailable/);
  });
  test("the unavailable message names the bridge", () => {
    expect(oscalExportErrorMessage(new APIError(404, "404 Not Found"))).toBe(
      OSCAL_UNAVAILABLE_MESSAGE,
    );
  });
});

describe("oscalExportErrorMessage", () => {
  test.each([
    [401, "invalid_token", /session has expired\. Sign in again/],
    [403, "forbidden", /don't have permission.*Ask an administrator/],
    [409, "audit period is not frozen (invariant 10)", /Freeze it, then/],
    [
      422,
      "compliance-trestle round-trip validation failed",
      /OSCAL validation/,
    ],
    [500, "500 Internal Server Error", /Try again/],
  ])("%i says what to do, not the platform's wording", (status, wire, says) => {
    const msg = oscalExportErrorMessage(new APIError(status, wire));
    expect(msg).toMatch(says);
    expect(msg).not.toContain(wire);
  });
  test("a period that is gone says so", () => {
    expect(
      oscalExportErrorMessage(
        new APIError(404, "audit period not found", PERIOD_NOT_FOUND_CODE),
      ),
    ).toBe("This audit period no longer exists.");
  });
  test("a non-API failure asks for a retry", () => {
    expect(oscalExportErrorMessage(new Error("network"))).toMatch(/Try again/);
  });
});
