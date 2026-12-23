// #3326 — the dashboard panel shows the day /calendar shows.

import { afterEach, describe, expect, it } from "vitest";

import type { CalendarEvent, CalendarEventType } from "@/lib/api/calendar";

import { upcomingRows } from "./upcoming-rows";

const zone = process.env.TZ;
afterEach(() => {
  if (zone === undefined) delete process.env.TZ;
  else process.env.TZ = zone;
});

const event = (type: CalendarEventType, starts_at: string): CalendarEvent => ({
  id: type,
  type,
  title: type,
  starts_at,
  related_entity_id: type,
  related_entity_kind: type,
  summary: "",
  status: "upcoming",
});

// Server order: by starts_at. 03:00 UTC on 1 April is 31 March in Denver.
const events = [
  event("audit", "2027-04-01T00:00:00Z"),
  event("control", "2027-04-01T03:00:00Z"),
];

const shown = (hydrated: boolean) =>
  upcomingRows(events, hydrated).map((r) => `${r.ev.id} ${r.month} ${r.day}`);

describe("upcoming rows", () => {
  it("places a control review on the viewer's day, and keeps day order", () => {
    process.env.TZ = "America/Denver";
    expect(shown(true)).toEqual(["control Mar 31", "audit Apr 01"]);
  });

  it("reads every date in UTC before hydration", () => {
    process.env.TZ = "America/Denver";
    expect(shown(false)).toEqual(["audit Apr 01", "control Apr 01"]);
  });
});
