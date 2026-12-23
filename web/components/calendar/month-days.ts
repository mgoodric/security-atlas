// The days of the month grid: the Sunday on or before the 1st through the
// Saturday on or after the last day.
//
// Each cell is built from its date parts at local NOON. Where daylight
// saving starts at midnight (America/Santiago), a loop that steps a
// midnight Date lands on 01:00 and stays there, so it passes a midnight end
// bound and drops the last cell (#3326).

export function monthGridDays(anchor: Date): Date[] {
  const y = anchor.getFullYear();
  const m = anchor.getMonth();
  const lead = new Date(y, m, 1, 12).getDay();
  const last = new Date(y, m + 1, 0, 12);
  const count = lead + last.getDate() + (6 - last.getDay());
  return Array.from(
    { length: count },
    (_, i) => new Date(y, m, i - lead + 1, 12),
  );
}
