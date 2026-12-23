// #3318 — shared body of the /calendar day-boundary specs. Each zone's
// `timezone-<zone>-3318.spec.ts` calls it with the days it expects.
//
// HERMETIC: route-mocks `/api/calendar` (slice 594 convention). The browser
// clock is pinned so the month grid opens on March 2027.

import { expect, test } from "./fixtures";

type Expected = {
  id: string;
  type: string;
  startsAt: string;
  // The "YYYY-MM-DD" day this viewer must see it on.
  day: string;
};

// "2027-03-01" -> the parts a viewer reads, built from the day itself.
function words(day: string) {
  const d = new Date(`${day}T00:00:00Z`);
  const part = (o: Intl.DateTimeFormatOptions) =>
    new Intl.DateTimeFormat("en-US", { ...o, timeZone: "UTC" }).format(d);
  return {
    month: part({ year: "numeric", month: "long" }),
    agenda: part({ weekday: "short", month: "short", day: "numeric" }),
    heading: part({
      weekday: "long",
      year: "numeric",
      month: "long",
      day: "numeric",
    }),
  };
}

export function calendarDaySpec(zone: string, events: Expected[]) {
  const body = JSON.stringify({
    events: [...events]
      // The server orders by starts_at.
      .sort((a, b) => a.startsAt.localeCompare(b.startsAt))
      .map((e) => ({
        id: e.id,
        type: e.type,
        title: e.id,
        starts_at: e.startsAt,
        related_entity_id: e.id,
        related_entity_kind: e.type,
        summary: "",
        status: "upcoming",
      })),
    count: events.length,
    from: "2027-02-01T00:00:00Z",
    to: "2027-05-01T00:00:00Z",
    truncated: false,
  });

  test.describe(`/calendar days in ${zone} (#3318)`, () => {
    test.beforeEach(async ({ authedPage: page }) => {
      await page.clock.setFixedTime(new Date("2027-03-15T12:00:00Z"));
      await page.route(/\/api\/calendar(\?.*)?$/, (route) =>
        route.fulfill({
          status: 200,
          contentType: "application/json",
          body,
        }),
      );
    });

    test("agenda lists each event under its own day and month", async ({
      authedPage: page,
    }) => {
      await page.goto("/calendar");
      const rows = page.locator("section li");
      await expect(rows).toHaveCount(events.length, { timeout: 30_000 });
      expect(
        await page.evaluate(
          () => Intl.DateTimeFormat().resolvedOptions().timeZone,
        ),
      ).toBe(zone);

      for (const e of events) {
        const w = words(e.day);
        // The page wraps the agenda in its own <section>, which holds every
        // month heading: match only the month's innermost section.
        const section = page
          .locator("section", {
            has: page.getByRole("heading", { name: w.month, exact: true }),
          })
          .filter({ hasNot: page.locator("section") });
        await expect(
          section.locator("li", { hasText: e.id }),
          `${e.id} under ${w.month}`,
        ).toContainText(`· ${w.agenda}`);
      }

      // Month headers and rows read in day order.
      const byDay = [...events].sort((a, b) => a.day.localeCompare(b.day));
      await expect(page.locator("section h2")).toHaveText([
        ...new Set(byDay.map((e) => words(e.day).month)),
      ]);
      const shown = await rows.allInnerTexts();
      expect(
        shown.map((t) => events.find((e) => t.includes(e.id))?.day),
      ).toEqual(byDay.map((e) => e.day));
    });

    test("month grid places each event on its own day", async ({
      authedPage: page,
    }) => {
      await page.goto("/calendar?view=month");
      await expect(
        page.getByRole("heading", { name: "March 2027", exact: true }),
      ).toBeVisible({ timeout: 30_000 });

      for (const e of events.filter((x) => x.day.startsWith("2027-03"))) {
        const n = Number(e.day.slice(8));
        // March's own cells: the grid also shows the neighbouring months.
        const cell = page
          .locator("div.grid-cols-7 > button:not(.bg-muted\\/20)")
          .nth(n - 1);
        await expect(cell, `${e.id} on ${e.day}`).toContainText(e.id);
        await cell.click();
        const dialog = page.getByRole("dialog");
        await expect(dialog).toHaveAttribute(
          "aria-label",
          `Events on ${e.day}`,
        );
        await expect(dialog.getByRole("heading")).toHaveText(
          words(e.day).heading,
        );
        await expect(dialog).toContainText(e.id);
        await dialog.getByRole("button", { name: "close" }).click();
      }
    });
  });
}
