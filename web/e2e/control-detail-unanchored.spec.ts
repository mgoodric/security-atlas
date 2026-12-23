// #3217 — a control with no SCF anchor stops claiming to have one.
//
// The Coverage section has two different empty states: the control is not
// mapped to an anchor, or its anchor has no framework mappings. HERMETIC:
// route-mocks the coverage BFF, so both states are fixed by the payload.

import type { Page, Route } from "@playwright/test";

import { expect, test } from "./fixtures";

const CONTROL_ID = "00000000-0000-4000-8000-000000003217";
const ANCHOR_ID = "00000000-0000-4000-8000-0000000032a0";

async function openControl(page: Page, anchor: object | null) {
  await page.route(`**/api/controls/${CONTROL_ID}/coverage`, (route: Route) =>
    route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        control: {
          id: CONTROL_ID,
          bundle_id: "access-review",
          version: 1,
          title: "Quarterly access review",
          control_family: "IAC",
          implementation_type: "manual",
          owner_role: "security_lead",
          lifecycle_state: "active",
          anchor_fit: anchor ? "exact" : "none",
          ...(anchor ? {} : { anchor_fit_note: "No SCF control fits." }),
        },
        anchor,
        requirements: [],
      }),
    }),
  );
  await page.goto(`/controls/${CONTROL_ID}`);
  const section = page.getByTestId("coverage-section");
  await expect(section).toBeVisible({ timeout: 30_000 });
  return section;
}

test.describe("control detail coverage empty states (#3217)", () => {
  test("an unanchored control says it is not mapped and earns no credit", async ({
    authedPage: page,
  }) => {
    const section = await openControl(page, null);

    await expect(section.getByTestId("coverage-unanchored")).toHaveText(
      "This control is not mapped to an SCF anchor, so it earns no framework credit until it is mapped.",
    );
    await expect(section).not.toContainText("Routed through");
    await expect(section).not.toContainText("It is anchored");
  });

  test("an anchor with no framework mappings is explained as that", async ({
    authedPage: page,
  }) => {
    const section = await openControl(page, {
      id: ANCHOR_ID,
      scf_id: "IAC-17",
      family: "IAC",
      title: "Periodic review",
    });

    await expect(section.getByTestId("coverage-empty")).toContainText(
      "the SCF anchor has no STRM edges to framework requirements yet",
    );
    await expect(section).toContainText("Routed through IAC-17");
    await expect(section.getByTestId("coverage-unanchored")).toHaveCount(0);
  });
});
