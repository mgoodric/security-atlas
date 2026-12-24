// Slice 166 — regression coverage for the production DoS bug surfaced by
// slice 165 iter 2.
//
// Pre-fix bug: the credentials table dereferenced `c.allowed_kinds.length`
// on the rendered row. When the backend returned `allowed_kinds: null`
// (the natural state of any newly-issued admin credential — pgx-go decodes
// the Postgres empty-text-array to a Go nil slice; Go's encoding/json then
// marshals nil to JSON null), the render threw `TypeError: Cannot read
// properties of null (reading 'length')`, React unmounted the page subtree,
// and Next.js showed its default error boundary.
//
// These tests lock the helper that replaced the deref. As long as the
// helper covers null + undefined + [] + non-empty, the render site is
// crash-proof.

import { describe, expect, test } from "vitest";

import {
  ALLOWED_KINDS_ANY,
  CALENDAR_ROTATE_REASON,
  calendarRotateReason,
  hasExpired,
  isAnyKind,
  kindsLabel,
  rotatedKeyStop,
  UNKNOWN_STOP_TIME,
  rotatedRotateReason,
} from "./allowed-kinds-display";

describe("kindsLabel", () => {
  test("null returns the ANY sentinel (the production crash case)", () => {
    // This is the bug-shaped artifact: pgx-go empty array -> Go nil ->
    // JSON null. The helper must NOT throw on null even though the
    // TypeScript type at the seam is `string[]`.
    expect(kindsLabel(null)).toBe(ALLOWED_KINDS_ANY);
  });

  test("undefined returns the ANY sentinel", () => {
    // Defensive: if the row arrives partial (e.g., a future endpoint that
    // doesn't include the field), we still don't throw.
    expect(kindsLabel(undefined)).toBe(ALLOWED_KINDS_ANY);
  });

  test("empty array returns the ANY sentinel", () => {
    // Semantically equivalent to null at the wire shape: both mean "any
    // kind." A backend that fixes the marshalling step will start sending
    // [] here; the UI must behave identically.
    expect(kindsLabel([])).toBe(ALLOWED_KINDS_ANY);
  });

  test("single kind joins to itself", () => {
    expect(kindsLabel(["evidence.kind.v1"])).toBe("evidence.kind.v1");
  });

  test("multiple kinds join with comma+space", () => {
    expect(kindsLabel(["evidence.kind.v1", "audit.event.v1"])).toBe(
      "evidence.kind.v1, audit.event.v1",
    );
  });

  test("preserves kind order from the input", () => {
    // The backend caller is the source of truth for ordering; the helper
    // does not sort.
    expect(kindsLabel(["b", "a", "c"])).toBe("b, a, c");
  });
});

describe("isAnyKind", () => {
  test("null is treated as any-kind (the production crash case)", () => {
    expect(isAnyKind(null)).toBe(true);
  });

  test("undefined is treated as any-kind", () => {
    expect(isAnyKind(undefined)).toBe(true);
  });

  test("empty array is treated as any-kind", () => {
    expect(isAnyKind([])).toBe(true);
  });

  test("non-empty array is NOT any-kind", () => {
    expect(isAnyKind(["evidence.kind.v1"])).toBe(false);
  });
});

describe("ALLOWED_KINDS_ANY", () => {
  test('sentinel value is the literal string "any"', () => {
    // Locks the label that the credentials table renders into a muted
    // span; changing this value is a visible UX change and must be
    // intentional.
    expect(ALLOWED_KINDS_ANY).toBe("any");
  });
});

describe("calendarRotateReason (#3384)", () => {
  test("a key that may read the calendar gets the reason", () => {
    expect(calendarRotateReason(["calendar.read.v1"])).toBe(
      CALENDAR_ROTATE_REASON,
    );
    expect(calendarRotateReason(["sast.scan.v1", "calendar.read.v1"])).toBe(
      CALENDAR_ROTATE_REASON,
    );
  });

  test("any other key stays rotatable", () => {
    expect(calendarRotateReason(null)).toBeUndefined();
    expect(calendarRotateReason(undefined)).toBeUndefined();
    expect(calendarRotateReason([])).toBeUndefined();
    expect(calendarRotateReason(["sast.scan.v1"])).toBeUndefined();
  });
});

describe("rotatedRotateReason (#3391)", () => {
  const now = new Date("2026-12-23T12:00:00Z");
  const works = (at: string) =>
    `This key was already rotated. It works until ${at} UTC.`;
  const stopped = (at: string) =>
    `This key was already rotated. It stopped working at ${at} UTC.`;

  test("a key that was not rotated may be rotated", () => {
    expect(rotatedRotateReason(undefined, undefined, now)).toBeUndefined();
    expect(
      rotatedRotateReason(null, "2026-12-24T00:00:00Z", now),
    ).toBeUndefined();
  });

  test("in its grace period, it says until when it works", () => {
    expect(
      rotatedRotateReason("2026-12-24T09:30:00+01:00", undefined, now),
    ).toBe(works("2026-12-24 08:30"));
  });

  test("past its grace period, it says it stopped", () => {
    expect(rotatedRotateReason("2026-12-22T09:30:00Z", null, now)).toBe(
      stopped("2026-12-22 09:30"),
    );
  });

  test("an expiry before the grace period ends wins, ahead of now", () => {
    expect(
      rotatedRotateReason("2026-12-30T00:00:00Z", "2026-12-25T06:00:00Z", now),
    ).toBe(works("2026-12-25 06:00"));
  });

  test("an expiry before the grace period ends wins, behind now", () => {
    expect(
      rotatedRotateReason("2026-12-30T00:00:00Z", "2026-12-23T06:00:00Z", now),
    ).toBe(stopped("2026-12-23 06:00"));
  });

  test("an expiry after the grace period ends changes nothing", () => {
    expect(
      rotatedRotateReason("2026-12-24T00:00:00Z", "2027-03-01T00:00:00Z", now),
    ).toBe(works("2026-12-24 00:00"));
  });
});

describe("rotatedKeyStop (#3410)", () => {
  const now = new Date("2026-12-23T12:00:00Z");
  const grace = "2026-12-30T00:00:00Z";

  test("the key's own expiry, when it comes before the grace period ends", () => {
    expect(rotatedKeyStop(grace, "2026-12-25T06:00:00Z", now)).toEqual({
      when: "2026-12-25 06:00 UTC",
      stopped: false,
    });
  });

  test("the end of the grace period, when it comes before the expiry", () => {
    expect(rotatedKeyStop(grace, "2027-03-01T00:00:00Z", now)).toEqual({
      when: "2026-12-30 00:00 UTC",
      stopped: false,
    });
  });

  test("the end of the grace period for a key without an expiry", () => {
    for (const expiresAt of [null, undefined]) {
      expect(rotatedKeyStop(grace, expiresAt, now)).toEqual({
        when: "2026-12-30 00:00 UTC",
        stopped: false,
      });
    }
  });

  test("a key already past its expiry has stopped", () => {
    expect(rotatedKeyStop(grace, "2026-12-22T09:30:00Z", now)).toEqual({
      when: "2026-12-22 09:30 UTC",
      stopped: true,
    });
  });

  test("a date that cannot be read gives the fallback, not a throw", () => {
    const fallback = { when: UNKNOWN_STOP_TIME, stopped: false };
    for (const retiresAt of ["", "not a date", undefined, null]) {
      expect(rotatedKeyStop(retiresAt as unknown as string, null, now)).toEqual(
        fallback,
      );
    }
    expect(rotatedKeyStop(grace, "not a date", now)).toEqual(fallback);
  });
});

describe("hasExpired (#3410)", () => {
  const now = new Date("2026-12-23T12:00:00Z");

  test("only a readable expiry in the past has passed", () => {
    expect(hasExpired("2026-12-22T00:00:00Z", now)).toBe(true);
    for (const expiresAt of [
      "2026-12-24T00:00:00Z",
      "not a date",
      "",
      null,
      undefined,
    ]) {
      expect(hasExpired(expiresAt, now)).toBe(false);
    }
  });
});
