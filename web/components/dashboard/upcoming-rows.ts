// "Coming up" places each event on the day /calendar places it on (#3326):
// a calendar day in UTC, a real instant (a control review) in the viewer's
// zone.

import { eventDayKey, eventTimeZone } from "@/components/calendar/event-day";
import type { CalendarEvent } from "@/lib/api/calendar";

export type UpcomingRow = { ev: CalendarEvent; month: string; day: string };

// `hydrated` is false for the server render and the hydrating pass, which
// do not know the viewer's zone: every date is read in UTC there, in the
// server's order, so the two match.
export function upcomingRows(
  events: CalendarEvent[],
  hydrated: boolean,
): UpcomingRow[] {
  // The server orders by starts_at, which is not day order once UTC days
  // and viewer days mix. The sort is stable.
  const ordered = hydrated
    ? [...events].sort((a, b) => eventDayKey(a).localeCompare(eventDayKey(b)))
    : events;
  return ordered.map((ev) => {
    const d = new Date(ev.starts_at);
    const timeZone = hydrated ? eventTimeZone(ev) : "UTC";
    return {
      ev,
      month: d.toLocaleString("en-US", { month: "short", timeZone }),
      day: d.toLocaleString("en-US", { day: "2-digit", timeZone }),
    };
  });
}
