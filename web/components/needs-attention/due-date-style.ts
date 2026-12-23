// #3342 — a needs-attention due date reads on the day "Coming up" and
// /calendar show: a control review is a real instant, so its day is the
// viewer's; every other due date is a calendar day, read in UTC.

import { eventTimeZone } from "@/components/calendar/event-day";
import type { TimestampStyle } from "@/lib/relative-time";

export function dueDateStyle(type: string): TimestampStyle {
  return eventTimeZone({ type }) === "UTC" ? "date" : "local-date";
}
