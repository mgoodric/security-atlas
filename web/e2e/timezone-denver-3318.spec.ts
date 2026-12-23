// #3318 — /calendar shows calendar days on their own day west of UTC, and
// real instants on the viewer's day. Runs only in the `chromium-denver`
// project (playwright.config.ts).

import { calendarDaySpec } from "./timezone-calendar-3318";

calendarDaySpec("America/Denver", [
  // Calendar days: 00:00 UTC is the previous evening in Denver.
  {
    id: "audit-first",
    type: "audit",
    startsAt: "2027-03-01T00:00:00Z",
    day: "2027-03-01",
  },
  {
    id: "vendor-last",
    type: "vendor",
    startsAt: "2027-03-31T00:00:00Z",
    day: "2027-03-31",
  },
  // A real instant: 03:00 UTC on 1 April is 31 March in Denver.
  {
    id: "control-instant",
    type: "control",
    startsAt: "2027-04-01T03:00:00Z",
    day: "2027-03-31",
  },
  // A type this version does not know is shown as a UTC calendar day.
  {
    id: "unknown-type",
    type: "not_a_known_type",
    startsAt: "2027-03-10T00:00:00Z",
    day: "2027-03-10",
  },
]);
