// #3326 — the dashboard's "Coming up" panel and /calendar show a control
// review on the same day, and so does "Needs attention" (#3342). Runs only
// in the `chromium-denver` project.
//
// HERMETIC: route-mocks `/api/calendar`, which both pages read, and
// `/api/needs-attention`.

import { expect, test } from "./fixtures";

// 03:00 UTC on 1 April is 31 March in Denver.
const body = JSON.stringify({
  events: [
    {
      id: "control-instant",
      type: "control",
      title: "control-instant",
      starts_at: "2027-04-01T03:00:00Z",
      related_entity_id: "control-instant",
      related_entity_kind: "control",
      summary: "",
      status: "upcoming",
    },
  ],
  count: 1,
  from: "2027-03-15T00:00:00Z",
  to: "2027-04-02T00:00:00Z",
  truncated: false,
});

const needsAttention = JSON.stringify({
  for: "me",
  items: [
    {
      band: "due_soon",
      type: "control",
      id: "control-instant",
      title: "control-instant",
      link: "/controls/control-instant",
      action: "Attest",
      due_at: "2027-04-01T03:00:00Z",
    },
  ],
  total: 1,
  counts: { due_soon: 1 },
  type_counts: { control: 1 },
  limit: 10,
  offset: 0,
});

test.describe("control review day on the dashboard and /calendar (#3326)", () => {
  test.beforeEach(async ({ authedPage: page, baseURL }) => {
    // Skip the server-side prefetch, which `page.route` cannot intercept
    // (see dashboard-prefetch.ts).
    await page.context().addCookies([
      {
        name: "e2e_no_prefetch",
        value: "1",
        url: baseURL ?? "http://localhost:3000",
      },
    ]);
    await page.clock.setFixedTime(new Date("2027-03-20T12:00:00Z"));
    await page.route(/\/api\/calendar(\?.*)?$/, (route) =>
      route.fulfill({ status: 200, contentType: "application/json", body }),
    );
    await page.route(/\/api\/needs-attention(\?.*)?$/, (route) =>
      route.fulfill({
        status: 200,
        contentType: "application/json",
        body: needsAttention,
      }),
    );
  });

  test("both show 31 March", async ({ authedPage: page }) => {
    await page.goto("/dashboard");
    const row = page.getByTestId("upcoming-row");
    await expect(row).toContainText("control-instant", { timeout: 30_000 });
    await expect(row).toContainText("Mar31");
    await expect(page.getByTestId("needs-attention-row")).toContainText(
      "Due Mar 31, 2027",
    );

    await page.goto("/calendar");
    await expect(
      page.locator("section li", { hasText: "control-instant" }),
    ).toContainText("· Wed, Mar 31");
  });
});
