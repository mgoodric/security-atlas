// #3219 — add the organisation's own framework from a CSV, then browse it.
//
// Runs against the real platform, in a tenant of its own
// (fixtures/e2e/framework-import-3219.sql). Each run uses its own framework
// name, so a rerun on the same database adds a new framework.

import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";
import { signInToTenant } from "./tenant-session";

const TENANT = "00000000-0000-0000-0000-3219a0000001";
const ADMIN = "44444444-4444-4444-4444-3219a0000101";

test.beforeAll(() => {
  seedFromFixture("framework-import-3219");
});

const SHEET = [
  "Requirement ID,Name,Notes",
  "A.1,Keep an asset list,Every device",
  "A.2,Review access,",
  "A.1,A repeated code,",
  ",A row without a code,",
].join("\n");

test("upload, preview, confirm and browse a framework with no mappings", async ({
  authedPage: page,
}) => {
  const name = `House rules ${Date.now()}`;
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });

  await page.goto("/catalog/frameworks");
  await page.getByRole("link", { name: "Add framework" }).click();

  await page.getByLabel("Framework name").fill(name);
  await page.getByLabel("Version").fill("2026");
  await page.getByLabel("Requirements file").setInputFiles({
    name: "house-rules.csv",
    mimeType: "text/csv",
    buffer: Buffer.from(SHEET),
  });
  await page.getByRole("button", { name: "Preview" }).click();

  await expect(page.getByTestId("framework-import-summary")).toContainText(
    "Headers read from row 1. 2 rows accepted, 2 rejected.",
  );
  await expect(page.getByTestId("framework-import-row")).toHaveCount(4);
  await expect(page.getByText("code already used on row 2")).toBeVisible();

  // A column the platform did not recognise is matched by hand.
  await page.getByLabel("Description (optional)").selectOption("Notes");
  await expect(page.getByText("Every device")).toBeVisible();

  await page
    .getByRole("button", { name: "Add 2 requirements and leave out 2 rows" })
    .click();

  await expect(page).toHaveURL(/\/catalog\/frameworks\/[0-9a-f-]{36}$/);
  const rows = page.getByTestId("framework-requirement");
  await expect(rows).toHaveCount(2);
  await expect(rows.getByText("Not mapped")).toHaveCount(2);
  await expect(page.getByText("Every device")).toBeVisible();

  await page.getByRole("link", { name: "A.1" }).click();
  await expect(
    page.getByRole("heading", { name: /A\.1 — Keep an asset list/ }),
  ).toBeVisible();

  await page.goto("/catalog/frameworks");
  await expect(page.getByText(name)).toBeVisible();
});
