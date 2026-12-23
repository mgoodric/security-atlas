// #3318 — which day a calendar event falls on for this viewer.
//
// `starts_at` is one field with two meanings. For a calendar day the server
// sends the day's UTC date (00:00 UTC, or a time of day that nothing reads),
// so it is placed and formatted in UTC (docs/audit-log/2084 D2). For a real
// instant it is placed and formatted in the viewer's own time zone.
//
// The record is keyed on CalendarEventType so a new event type does not
// compile until it is classified. The ICS feed makes the same split in
// internal/api/calendar/ics.go; event_day_sync_test.go there fails if the
// two drift, and it parses the record below.

import type { CalendarEvent, CalendarEventType } from "@/lib/api/calendar";

type DayKind = "calendar-day" | "instant";

export const EVENT_DAY_KIND: Record<CalendarEventType, DayKind> = {
  audit: "calendar-day",
  exception: "calendar-day",
  policy: "calendar-day",
  vendor: "calendar-day",
  risk: "calendar-day",
  action_plan: "calendar-day",
  policy_ack: "calendar-day",
  offboarding: "calendar-day",
  // last evaluation + cadence, or now() for a never-evaluated control.
  control: "instant",
};

/** A Date's LOCAL calendar day as "YYYY-MM-DD". */
export function isoDay(d: Date): string {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(
    2,
    "0",
  )}-${String(d.getDate()).padStart(2, "0")}`;
}

/** The `timeZone` to format an event's date in; undefined is the viewer's. */
export function eventTimeZone(ev: { type: string }): "UTC" | undefined {
  return EVENT_DAY_KIND[ev.type as CalendarEventType] === "instant"
    ? undefined
    : "UTC";
}

/** The "YYYY-MM-DD" day an event is listed and placed on. */
export function eventDayKey(ev: CalendarEvent): string {
  const d = new Date(ev.starts_at);
  return eventTimeZone(ev) === "UTC" ? d.toISOString().slice(0, 10) : isoDay(d);
}
