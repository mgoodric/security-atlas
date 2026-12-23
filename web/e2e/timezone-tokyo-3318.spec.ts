// #3318 — /calendar shows calendar days on their own day east of UTC, and
// real instants on the viewer's day. Runs only in the `chromium-tokyo`
// project (playwright.config.ts).

import { calendarDaySpec } from "./timezone-calendar-3318";

calendarDaySpec("Asia/Tokyo", [
  {
    id: "audit-first",
    type: "audit",
    startsAt: "2027-03-01T00:00:00Z",
    day: "2027-03-01",
  },
  // Calendar days that carry a time of day: 20:00 UTC is already the next
  // morning in Tokyo, and the day must not move.
  {
    id: "risk-last",
    type: "risk",
    startsAt: "2027-03-31T20:00:00Z",
    day: "2027-03-31",
  },
  // A real instant at that same moment is 1 April in Tokyo.
  {
    id: "control-instant",
    type: "control",
    startsAt: "2027-03-31T20:00:00Z",
    day: "2027-04-01",
  },
  {
    id: "vendor-april",
    type: "vendor",
    startsAt: "2027-04-30T00:00:00Z",
    day: "2027-04-30",
  },
]);
