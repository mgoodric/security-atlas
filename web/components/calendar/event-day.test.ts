// #3318 — which day an event is placed on. Zone-independent: the instant
// cases build their input from local date parts.

import { describe, expect, it } from "vitest";

import type { CalendarEvent, CalendarEventType } from "@/lib/api/calendar";

import { EVENT_DAY_KIND, eventDayKey, eventTimeZone } from "./event-day";

const event = (type: CalendarEventType, starts_at: string): CalendarEvent => ({
  id: "1",
  type,
  title: "t",
  starts_at,
  related_entity_id: "1",
  related_entity_kind: type,
  summary: "",
  status: "upcoming",
});

describe("event day", () => {
  it("treats only control reviews as instants", () => {
    const instants = Object.entries(EVENT_DAY_KIND)
      .filter(([, kind]) => kind === "instant")
      .map(([type]) => type);
    expect(instants).toEqual(["control"]);
  });

  it("places a calendar day on its UTC date at either end of the day", () => {
    for (const at of ["2027-03-01T00:00:00Z", "2027-03-01T23:59:59Z"]) {
      const ev = event("audit", at);
      expect(eventDayKey(ev)).toBe("2027-03-01");
      expect(eventTimeZone(ev)).toBe("UTC");
    }
  });

  it("places an instant on the viewer's local date", () => {
    for (const local of [
      new Date(2027, 2, 1, 0, 0),
      new Date(2027, 2, 1, 23, 59),
    ]) {
      const ev = event("control", local.toISOString());
      expect(eventDayKey(ev)).toBe("2027-03-01");
      expect(eventTimeZone(ev)).toBeUndefined();
    }
  });

  it("reads a type this version does not know as a UTC calendar day", () => {
    const ev = event(
      "not_a_known_type" as CalendarEventType,
      "2027-03-01T00:00:00Z",
    );
    expect(eventTimeZone(ev)).toBe("UTC");
    expect(eventDayKey(ev)).toBe("2027-03-01");
  });
});
