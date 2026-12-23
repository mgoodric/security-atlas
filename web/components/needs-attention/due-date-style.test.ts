// #3342 — "Needs attention" and "Coming up" show one review on one day.

import { afterEach, describe, expect, it } from "vitest";

import { upcomingRows } from "@/components/dashboard/upcoming-rows";
import type { CalendarEvent } from "@/lib/api/calendar";
import { formatTimestamp } from "@/lib/relative-time";

import { dueDateStyle } from "./due-date-style";

const zone = process.env.TZ;
afterEach(() => {
  if (zone === undefined) delete process.env.TZ;
  else process.env.TZ = zone;
});

// 03:00 UTC on 1 April is 31 March in Denver.
const due = "2027-04-01T03:00:00Z";

// What <Timestamp> prints once hydrated: no timeZone, so the viewer's.
const shown = (type: string) =>
  formatTimestamp(due, { style: dueDateStyle(type), locale: "en-US" }).text;

describe("needs-attention due date", () => {
  it("shows a control review on the day Coming up shows", () => {
    process.env.TZ = "America/Denver";
    const event: CalendarEvent = {
      id: "c",
      type: "control",
      title: "c",
      starts_at: due,
      related_entity_id: "c",
      related_entity_kind: "control",
      summary: "",
      status: "upcoming",
    };
    const [row] = upcomingRows([event], true);
    expect(`${row.month} ${row.day}`).toBe("Mar 31");
    expect(shown("control")).toBe("Mar 31, 2027");
  });

  it("keeps every other due date on its UTC day", () => {
    process.env.TZ = "America/Denver";
    for (const type of [
      "exception",
      "policy",
      "vendor",
      "risk",
      "action_plan",
      "policy_ack",
    ]) {
      expect(shown(type)).toBe("Apr 1, 2027");
    }
  });
});
