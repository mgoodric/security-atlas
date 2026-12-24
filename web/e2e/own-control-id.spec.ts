// #3344 — rendered checks: a control with the organisation's own ID is
// named by it, superseded versions included, and an ID two controls share
// is never resolved to one of them. Real platform, no route mocks;
// `fixtures/e2e/own-control-id.sql` seeds a tenant of its own.
//
// Hard rule (P0-A9): neutral test strings only; no vendor-prefixed
// tokens.

import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";
import { signInToTenant } from "./tenant-session";

const TENANT = "00000000-0000-0000-0000-334400000001";
const CURRENT = "33440000-0000-0000-0000-000000000c01";
const OLD = "33440000-0000-0000-0000-000000000c02";
const TWIN_B = "33440000-0000-0000-0000-000000000c04";
const EXCEPTION = "33440000-0000-0000-0000-0000000e0001";
const RISK = "33440000-0000-0000-0000-00000000d001";
const REQUIREMENT = "33440000-0000-0000-0000-00000000b001";
const EVIDENCE = "33440000-0000-0000-0000-0000000f1001";

const CURRENT_LABEL = "ACME-21 Own ID current control";
const OLD_LABEL = "ACME-20 Own ID superseded control";
const AUDITOR = "33440000-0000-0000-0000-0000000a0001";
const SLOW = { timeout: 30_000 };

test.describe("controls named by the organisation's own ID (#3344)", () => {
  test.beforeAll(() => {
    seedFromFixture("own-control-id");
  });

  test.beforeEach(async ({ page }) => {
    await signInToTenant(page, {
      tenantId: TENANT,
      roles: ["admin"],
      superAdmin: true,
    });
  });

  test("control detail heading and breadcrumb", async ({ page }) => {
    await page.goto(`/controls/${CURRENT}`);
    await expect(page.getByTestId("control-title")).toHaveText(
      CURRENT_LABEL,
      SLOW,
    );
    await expect(page.getByTestId("control-detail-breadcrumb-leaf")).toHaveText(
      "ACME-21",
    );
  });

  test("exceptions list and detail, on a superseded version", async ({
    page,
  }) => {
    await page.goto("/exceptions");
    await expect(page.getByTestId("exceptions-row-control-id")).toHaveText(
      "ACME-20",
      SLOW,
    );
    await page.goto(`/exceptions/${EXCEPTION}`);
    await expect(page.getByTestId("exception-title")).toHaveText(
      `Exception: ${OLD_LABEL}`,
      SLOW,
    );
  });

  test("a risk's link to a superseded version", async ({ page }) => {
    await page.goto(`/risks/${RISK}`);
    await expect(page.getByTestId(`risk-controls-row-${OLD}`)).toContainText(
      OLD_LABEL,
      SLOW,
    );
  });

  test("audit workspace, adding by own ID", async ({ page }) => {
    await signInToTenant(page, {
      tenantId: TENANT,
      userId: `user:${AUDITOR}`,
      roles: ["auditor"],
    });
    await page.goto(`/audit/${OLD}`);
    await expect(page.getByTestId("control-workspace")).toContainText(
      OLD_LABEL,
      SLOW,
    );

    const input = page.getByTestId("add-control-input");
    const submit = page.getByTestId("add-control-submit");
    await input.fill("ACME-21");
    await submit.click();
    await expect(
      page.getByTestId("control-nav-item").filter({ hasText: CURRENT_LABEL }),
    ).toBeVisible(SLOW);

    // Two controls share ACME-DUP: neither is added until one is chosen.
    const items = page.getByTestId("control-nav-item");
    const before = await items.count();
    await input.fill("ACME-DUP");
    await submit.click();
    const choices = page.getByTestId("add-control-choice");
    await expect(choices).toHaveCount(2, SLOW);
    await expect(items).toHaveCount(before);
    await choices.filter({ hasText: "own-id-twin-b" }).click();
    await expect(items).toHaveCount(before + 1);
    await expect(
      page.locator(`[data-testid="control-nav-item"][href="/audit/${TWIN_B}"]`),
    ).toHaveText("ACME-DUP Own ID second twin");

    await input.fill("ACME-99");
    await submit.click();
    await expect(page.getByTestId("add-control-error")).toBeVisible(SLOW);
    await expect(items).toHaveCount(before + 1);
  });

  test("evidence detail", async ({ page }) => {
    await page.goto(`/evidence/${EVIDENCE}`);
    await expect(page.getByRole("link", { name: CURRENT_LABEL })).toBeVisible(
      SLOW,
    );
  });

  test("attest page", async ({ page }) => {
    await page.goto(`/controls/${CURRENT}/attest`);
    await expect(page.getByRole("main")).toContainText(CURRENT_LABEL, SLOW);
  });

  test("requirement page", async ({ page }) => {
    await page.goto(`/requirements/${REQUIREMENT}`);
    await expect(
      page.getByRole("main").getByText("ACME-21", { exact: true }),
    ).toBeVisible(SLOW);
  });
});
