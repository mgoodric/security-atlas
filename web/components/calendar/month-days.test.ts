// #3326 — the month grid has every day, in zones where daylight saving
// starts at midnight too.

import { afterEach, describe, expect, it } from "vitest";

import { isoDay } from "./event-day";
import { monthGridDays } from "./month-days";

const zone = process.env.TZ;
afterEach(() => {
  if (zone === undefined) delete process.env.TZ;
  else process.env.TZ = zone;
});

// Every calendar day from `first` to `last`, stepped in UTC.
function span(first: string, last: string): string[] {
  const out: string[] = [];
  const end = Date.parse(`${last}T00:00:00Z`);
  for (let t = Date.parse(`${first}T00:00:00Z`); t <= end; t += 86_400_000) {
    out.push(new Date(t).toISOString().slice(0, 10));
  }
  return out;
}

describe("month grid days", () => {
  it.each([
    // Daylight saving starts at 00:00 on 3 September 2028.
    ["America/Santiago", 2028, 8, "2028-08-27", "2028-09-30"],
    // It starts on the 1st itself: 1 September 2024 has no midnight.
    ["America/Santiago", 2024, 8, "2024-09-01", "2024-10-05"],
    ["UTC", 2027, 2, "2027-02-28", "2027-04-03"],
  ])("%s %i month %i", (tz, year, month, first, last) => {
    process.env.TZ = tz;
    expect(Intl.DateTimeFormat().resolvedOptions().timeZone).toBe(tz);
    expect(monthGridDays(new Date(year, month, 1)).map(isoDay)).toEqual(
      span(first, last),
    );
  });
});
