// #3219 — add the organisation's own framework from a CSV, then browse it.
//
// Runs against the real platform, in a tenant of its own
// (fixtures/e2e/framework-import-3219.sql, which also seeds the SCF anchor the
// #3220 test maps to). Each run uses its own framework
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

// #3220 — map a requirement of an uploaded framework to an SCF anchor, then
// retire the mapping.
test("map an uploaded requirement to SCF and retire the mapping", async ({
  authedPage: page,
}) => {
  // Long and non-ASCII: its slug must still list and retire.
  const name = `Exigences de sécurité ${"très ".repeat(12)}${Date.now()}`;
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });

  await page.goto("/catalog/frameworks");
  await page.getByRole("link", { name: "Add framework" }).click();
  await page.getByLabel("Framework name").fill(name);
  await page.getByLabel("Version").fill("1");
  await page.getByLabel("Requirements file").setInputFiles({
    name: "rules.csv",
    mimeType: "text/csv",
    buffer: Buffer.from("Code,Title\nA.1,Use two factors\nA.2,Other"),
  });
  await page.getByRole("button", { name: "Preview" }).click();
  await page.getByRole("button", { name: "Add 2 requirements" }).click();
  await expect(page).toHaveURL(/\/catalog\/frameworks\/[0-9a-f-]{36}$/);
  const list = page.url();

  await page.getByRole("link", { name: "A.1" }).click();
  await expect(page.getByTestId("requirement-not-mapped")).toBeVisible();
  const form = page.getByTestId("add-mapping-form");
  await form.getByLabel("SCF anchor").fill("ZZ-3220");
  await form.getByRole("button", { name: /^ZZ-3220 / }).click();
  await expect(form.getByRole("button", { name: "Change" })).toBeFocused();
  await form.getByRole("button", { name: "Change" }).click();
  await expect(form.getByLabel("SCF anchor")).toBeFocused();
  await form.getByRole("button", { name: /^ZZ-3220 / }).click();
  await form.getByLabel("Relationship").selectOption("equal");
  await form.getByLabel("Strength (0 to 1)").fill("0.75");
  await form.getByLabel("Rationale").fill("Same intent");
  await form.getByRole("button", { name: "Add mapping" }).click();

  const mapping = page.getByTestId("requirement-mapping-row");
  await expect(mapping).toContainText("ZZ-3220");
  await expect(page.getByTestId("requirement-not-mapped")).toHaveCount(0);

  await page.goto(list);
  await expect(page.getByText("1 of 2 requirements mapped")).toBeVisible();
  await page.getByText("Show only unmapped").click();
  await expect(page.getByTestId("framework-requirement")).toHaveCount(1);

  // Load the second requirement's mapping from a file, using the values the
  // card shows.
  const card = page.getByTestId("mapping-import");
  const [slug, version, release] = await card.locator("code").allInnerTexts();
  await card.getByLabel("Mappings file").setInputFiles({
    name: "mappings.csv",
    mimeType: "text/csv",
    buffer: Buffer.from(
      "framework,framework_version,requirement_code,scf_release,anchor_code,relationship_type,strength,rationale,source_ref\n" +
        `${slug},${version},A.2,${release},ZZ-3220,subset_of,0.5,From a file,e2e\n`,
    ),
  });
  await card.getByRole("button", { name: "Load mappings" }).click();
  await expect(card.getByTestId("mapping-import-result")).toContainText(
    "1 mappings loaded.",
  );
  await expect(page.getByText("2 of 2 requirements mapped")).toBeVisible();

  // Nothing is unmapped now, so show the whole list again.
  await page.getByText("Show only unmapped").click();
  await page.getByRole("link", { name: "A.1" }).click();
  await mapping.getByRole("button", { name: "Retire" }).click();
  await mapping.getByLabel("Reason for retiring").fill("Wrong anchor");
  await mapping.getByRole("button", { name: "Retire mapping" }).click();
  await expect(page.getByTestId("requirement-not-mapped")).toBeVisible();
});
