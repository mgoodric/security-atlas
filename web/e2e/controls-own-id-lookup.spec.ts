// #3216 — the /controls "Control ID" lookup finds a control by the
// organisation's own ID, and the list leads with that ID.
//
// HERMETIC: the list BFF is route-mocked. The fake applies `ref` the way
// the platform does; the SQL behind it is pinned by
// internal/api/controls/own_id_integration_test.go.

import type { Page, Route } from "@playwright/test";

import { expect, test } from "./fixtures";

const id = (n: number) =>
  `c3216000-0000-4000-8000-${String(n).padStart(12, "0")}`;
const base = {
  control_family: "Test (3216)",
  lifecycle_state: "active",
  scf_anchor_id: null,
  frameworks: [],
  state: null,
};
const controls = [
  {
    ...base,
    id: id(1),
    title: "Own ID control (3216)",
    org_control_id: "ACME-01",
    scf_id: "TST-01",
    bundle_id: "c3216-1",
  },
  {
    ...base,
    id: id(2),
    title: "Plain control (3216)",
    org_control_id: "",
    scf_id: "TST-02",
    bundle_id: "c3216-2",
  },
];

async function mockBFFs(page: Page) {
  await page.route("**/api/controls**", async (route: Route) => {
    const url = new URL(route.request().url());
    if (url.pathname === "/api/controls-list") {
      const ref = url.searchParams.get("ref")?.toLowerCase();
      const rows = ref
        ? controls.filter((c) => c.org_control_id?.toLowerCase() === ref)
        : controls;
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          controls: rows,
          count: rows.length,
          total: rows.length,
          families: ["Test (3216)"],
          has_org_control_ids: true,
        }),
      });
      return;
    }
    if (url.pathname === "/api/controls") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          anchors: [],
          total: 0,
          catalog_total: 1451,
          with_control_total: 2,
        }),
      });
      return;
    }
    await route.fallback();
  });
}

test.describe("/controls Control ID lookup (#3216)", () => {
  test("finds a control by its own ID and clears again", async ({
    authedPage: page,
  }) => {
    await mockBFFs(page);
    await page.goto("/controls");
    const table = page.getByTestId("list-table-wrap");
    const rows = table.getByTestId("list-table-row");
    await expect(rows).toHaveCount(2);
    await expect(
      table.getByRole("columnheader", { name: "Control ID" }),
    ).toBeVisible();
    await expect(rows.first()).toContainText("ACME-01");
    await expect(
      rows.first().getByTestId("controls-row-scf-secondary"),
    ).toContainText("TST-01");

    await page.getByTestId("controls-ref-input").fill("acme-01");
    await page.getByTestId("controls-ref-submit").click();
    await page.waitForURL((u) => u.searchParams.get("ref") === "acme-01");
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toContainText("Own ID control (3216)");

    await page.getByTestId("controls-ref-input").fill("");
    await page.getByTestId("controls-ref-submit").click();
    await page.waitForURL((u) => !u.searchParams.has("ref"));
    await expect(rows).toHaveCount(2);
  });
});
