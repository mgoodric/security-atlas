// Slice 613 — Playwright E2E for the per-tenant control-bundle gate-policy
// control in Settings → Tenant.
//
// HERMETIC BY CONSTRUCTION (b219 lesson, CLAUDE.md):
//   - This spec route-mocks the BFF GET `/api/me/tenants` so the rendered
//     TenantSection has a deterministic current tenant id — it does NOT
//     depend on the shared docker-compose DB seed for the tenant directory
//     (slice 594 b219 took two resumes for exactly that non-determinism).
//   - GET and PATCH `/api/tenants/{id}` are mocked too: the control shows only
//     what a read returned (#3243). The real platform is exercised by
//     self-approval-setting.spec.ts.
//
// The seed bearer is is_admin=true (slice 082 harness), so the admin-gated
// TenantSection (and the gate-policy control inside it) renders.
//
// Run locally:
//   cd web
//   npx playwright install chromium     # once per machine
//   npx playwright test e2e/settings-gate-policy.spec.ts

import { expect, test } from "./fixtures";

const MOCK_TENANT_ID = "11111111-2222-3333-4444-555555555555";

// Route-mock the tenant directory so TenantSection has a deterministic
// current tenant to PATCH against. This replaces the shared-DB read.
async function mockTenantDirectory(page: import("@playwright/test").Page) {
  await page.route("**/api/me/tenants", async (route) => {
    if (route.request().method() === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          tenants: [
            { id: MOCK_TENANT_ID, name: "Hermetic Tenant", current: true },
          ],
        }),
      });
      return;
    }
    await route.continue();
  });
}

// Stands in for the platform's tenant row: GET returns what is stored, PATCH
// stores. `failRead` / `failSave` answer 500 instead.
async function mockTenant(
  page: import("@playwright/test").Page,
  stored: string,
) {
  const tenant = { stored, failRead: false, failSave: false, sent: "" };
  await mockTenantDirectory(page);
  await page.route(`**/api/tenants/${MOCK_TENANT_ID}`, async (route) => {
    const write = route.request().method() === "PATCH";
    if (write) {
      const body = JSON.parse(route.request().postData() ?? "{}") as {
        bundle_gate_mode?: string;
      };
      if (body.bundle_gate_mode === undefined) return route.fallback();
      tenant.sent = body.bundle_gate_mode;
    }
    if (write ? tenant.failSave : tenant.failRead) {
      return route.fulfill({ status: 500, json: { error: "boom" } });
    }
    if (write) tenant.stored = tenant.sent;
    await route.fulfill({
      status: 200,
      json: {
        tenant: {
          id: MOCK_TENANT_ID,
          name: "Hermetic Tenant",
          bundle_gate_mode: tenant.stored,
        },
      },
    });
  });
  return tenant;
}

test.describe("/settings tenant gate-policy control (slice 613)", () => {
  test("AC-1: a load and a reload show the stored mode and its explanation", async ({
    authedPage: page,
  }) => {
    const tenant = await mockTenant(page, "advisory");
    await page.goto("/settings");

    const select = page.getByTestId("settings-tenant-gate-policy-select");
    await expect(select).toHaveValue("advisory");
    // AC-3: a one-line explanation is shown for the selected mode.
    const desc = page.getByTestId("settings-tenant-gate-policy-description");
    await expect(desc).toContainText(
      "Accept a bundle even when its tests fail",
    );

    tenant.stored = "mandatory_tests";
    await page.reload();
    await expect(select).toHaveValue("mandatory_tests");
  });

  test("AC-3: changing the select swaps the explanation without a network write", async ({
    authedPage: page,
  }) => {
    const tenant = await mockTenant(page, "strict");
    await page.goto("/settings");

    const select = page.getByTestId("settings-tenant-gate-policy-select");
    await select.selectOption("mandatory_tests");

    const desc = page.getByTestId("settings-tenant-gate-policy-description");
    await expect(desc).toContainText("Reject a bundle that carries no tests");
    expect(tenant.sent).toBe("");
  });

  test("AC-2: Save PATCHes the chosen mode and reflects the persisted value", async ({
    authedPage: page,
  }) => {
    const tenant = await mockTenant(page, "strict");
    await page.goto("/settings");

    const select = page.getByTestId("settings-tenant-gate-policy-select");
    await select.selectOption("advisory");
    await page.getByTestId("settings-tenant-gate-policy-save").click();

    await expect(
      page.getByTestId("settings-tenant-gate-policy-saved"),
    ).toContainText("advisory");
    expect(tenant.sent).toBe("advisory");
    await expect(select).toHaveValue("advisory");
  });

  // #3278: a re-read can bring another admin's value.
  test("a save is not credited once someone else's value is read", async ({
    authedPage: page,
  }) => {
    const tenant = await mockTenant(page, "strict");
    let reads = 0;
    page.on("response", (r) => {
      if (r.request().method() !== "GET") return;
      if (r.url().endsWith(`/api/tenants/${MOCK_TENANT_ID}`)) reads += 1;
    });
    // What TanStack Query listens for when the tab gets focus again.
    const focus = async () => {
      const before = reads;
      await page.evaluate(() => {
        window.dispatchEvent(new Event("visibilitychange"));
      });
      await expect.poll(() => reads).toBeGreaterThan(before);
    };
    await page.goto("/settings");

    const select = page.getByTestId("settings-tenant-gate-policy-select");
    const saved = page.getByTestId("settings-tenant-gate-policy-saved");
    await select.selectOption("advisory");
    await page.getByTestId("settings-tenant-gate-policy-save").click();
    await expect(saved).toContainText("advisory");

    await focus();
    await expect(select).toHaveValue("advisory");
    await expect(saved).toContainText("advisory");

    tenant.stored = "mandatory_tests";
    await focus();
    await expect(select).toHaveValue("mandatory_tests");
    await expect(saved).toHaveCount(0);

    // Put back by them, it still is not this user's save.
    tenant.stored = "advisory";
    await focus();
    await expect(select).toHaveValue("advisory");
    await expect(saved).toHaveCount(0);
  });

  test("a failed read shows the value as unknown, never strict", async ({
    authedPage: page,
  }) => {
    const tenant = await mockTenant(page, "advisory");
    tenant.failRead = true;
    await page.goto("/settings");

    const control = page.getByTestId("settings-tenant-gate-policy");
    await expect(
      control.getByTestId("settings-tenant-gate-policy-unknown"),
    ).toBeVisible({ timeout: 30_000 });
    await expect(control.getByRole("combobox")).toHaveCount(0);
    await expect(control.getByRole("button")).toHaveCount(0);
  });

  test("a failed save reads the stored mode again", async ({
    authedPage: page,
  }) => {
    const tenant = await mockTenant(page, "advisory");
    tenant.failSave = true;
    await page.goto("/settings");

    const select = page.getByTestId("settings-tenant-gate-policy-select");
    await select.selectOption("mandatory_tests");
    await page.getByTestId("settings-tenant-gate-policy-save").click();

    await expect(
      page.getByTestId("settings-tenant-gate-policy-error"),
    ).toBeVisible();
    await expect(select).toHaveValue("advisory");
    await expect(
      page.getByTestId("settings-tenant-gate-policy-save"),
    ).toBeDisabled();
  });
});
