// #3510 — open findings show the control and scope names stored in the pack,
// and a pack stored without names still shows its ids. The pack read is mocked;
// the platform behaviour is covered by the Go integration tests.

import { ATLAS_JWT_COOKIE } from "../lib/auth";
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

// A tenant of its own, from fixtures/e2e/board-pack-3510.sql.
const TENANT_ID = "00000000-0000-0000-0000-000000003510";
const ANY_UUID =
  /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/i;

test.describe("a newly generated board pack", () => {
  test.beforeAll(() => {
    seedFromFixture("board-pack-3510");
  });

  test("shows no record id anywhere on the page", async ({ page, baseURL }) => {
    const atlas = process.env.ATLAS_HTTP_URL ?? "http://localhost:8080";
    const issued = await fetch(`${atlas}/v1/test/issue-jwt`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        tenant_id: TENANT_ID,
        roles: ["admin"],
        super_admin: true,
      }),
    });
    expect(issued.ok).toBe(true);
    const { token } = (await issued.json()) as { token: string };
    // Board reporting ships off, and a new tenant keeps the default.
    const enabled = await fetch(`${atlas}/v1/admin/features/board.reporting`, {
      method: "PATCH",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${token}`,
      },
      body: JSON.stringify({ enabled: true, reason: "e2e #3510" }),
    });
    expect(enabled.ok).toBe(true);
    await page
      .context()
      .addCookies([{ name: ATLAS_JWT_COOKIE, value: token, url: baseURL! }]);

    const generated = await page.request.post("/api/board-packs", {
      data: { period_end: "2026-03-31" },
    });
    expect(generated.status()).toBe(201);
    const { id } = (await generated.json()) as { id: string };
    await page.goto(`/board-packs/${id}`);

    await expect(page.getByTestId("top-risks-table")).toContainText(
      "Unrotated signing key",
      { timeout: 30_000 },
    );
    await expect(page.getByTestId("findings-list")).toContainText(
      "Quarterly access review",
    );
    await expect(page.getByTestId("findings-list")).toContainText(
      "Production EU",
    );
    expect(await page.locator("body").innerText()).not.toMatch(ANY_UUID);
  });
});
