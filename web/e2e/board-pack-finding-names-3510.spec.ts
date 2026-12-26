// #3510 — open findings show the control and scope names stored in the pack,
// and a pack stored without names still shows its ids. The pack read is mocked;
// the platform behaviour is covered by the Go integration tests.

import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";

// Mirrors the id in fixtures/e2e/board-pack-detail.sql.
const PACK_ID = "21800000-0000-4000-8000-000000000218";
const CONTROL_ID = "35100000-0000-4000-8000-000000000001";

test.describe("board pack finding names", () => {
  test.beforeAll(() => {
    seedFromFixture("board-pack-detail");
  });

  test("named findings show names, unnamed ones their ids", async ({
    authedPage: page,
  }) => {
    await page.route(`**/api/board-packs/${PACK_ID}`, async (route) => {
      const response = await route.fetch();
      const pack = await response.json();
      const finding = {
        control_id: CONTROL_ID,
        scope_cell_id: "35100000-0000-4000-8000-000000000002",
        evaluated_at: "2026-03-20T08:00:00Z",
        freshness_status: "stale",
      };
      pack.content.sections.open_findings = {
        key: "open_findings",
        title: "Open findings",
        templated_text: "2 open findings.",
        override_text: "",
        approved: false,
        data: {
          findings: [
            {
              ...finding,
              evaluation_id: "e1",
              org_control_id: "ACME-21",
              control_name: "Access <review> & sign-off",
              scope_name: "Prod / <EU>",
            },
            { ...finding, evaluation_id: "e2" },
          ],
          findings_count: 2,
        },
      };
      await route.fulfill({ response, json: pack });
    });
    await page.goto(`/board-packs/${PACK_ID}`);

    const rows = page.getByTestId("findings-list").getByRole("listitem");
    await expect(rows.first()).toContainText(
      "ACME-21 Access <review> & sign-off",
      { timeout: 30_000 },
    );
    await expect(rows.first()).toContainText("Prod / <EU>");
    await expect(rows.first()).not.toContainText(CONTROL_ID);
    await expect(rows.nth(1)).toContainText(CONTROL_ID);
  });
});
