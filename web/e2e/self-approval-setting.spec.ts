// #3210 — a one-admin organisation, end to end against the real platform.
//
//   1. The only admin submits a framework scope, an exception and a policy.
//      Approving each is refused, and the page says a second person is
//      needed, names Allow self-approval and links to it.
//   2. The admin follows the link, turns the setting on, and it is still on
//      after a reload.
//   3. The admin approves the scope; it shows "Self-approved".
//   4. A failed read shows the value as unknown; a save whose response is
//      lost is read again.
//   5. A grc_engineer sees no switch, and the platform refuses their write.
//
// The tenant, its two members, the control and the framework version are
// the spec's own (fixtures/e2e/self-approval-setting.sql), reset each run.
//
// Hard rule (P0-A9 / GitGuardian): every id is a neutral test string.

import type { Page } from "@playwright/test";

import { ATLAS_JWT_COOKIE } from "../lib/auth";
import { expectNoSeriousAxe, seriousAxeViolations } from "./axe-gate";
import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";

const TENANT = "00000000-0000-0000-0000-000000003210";
const ADMIN = "44444444-4444-4444-4444-444444443210";
const ENGINEER = "44444444-4444-4444-4444-444444443211";
const CONTROL = "00000000-0000-0000-0000-3210c000c001";
const FV = "e2e32100-0000-0000-0000-0000000f0002";
const RUN = Date.now().toString(36);
const SCOPE = `Whole company (self-approval-3210 ${RUN})`;

function atlasBaseURL(): string {
  return process.env.ATLAS_HTTP_URL ?? "http://localhost:8080";
}

async function mintJWT(user: string, role: string): Promise<string> {
  const url = `${atlasBaseURL()}/v1/test/issue-jwt`;
  const res = await fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      tenant_id: TENANT,
      user_id: `user:${user}`,
      roles: [role],
      super_admin: false,
    }),
  });
  if (!res.ok) {
    throw new Error(
      `#3210: ${url} returned ${res.status}: ${await res.text()}`,
    );
  }
  const parsed = (await res.json()) as { token?: string };
  if (!parsed.token) throw new Error(`#3210: ${url} returned no token`);
  return parsed.token;
}

/** Calls the platform as `bearer`; throws on a non-2xx. */
async function platform(
  bearer: string,
  method: string,
  path: string,
  body?: unknown,
): Promise<Record<string, unknown>> {
  const res = await fetch(`${atlasBaseURL()}${path}`, {
    method,
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) {
    throw new Error(
      `#3210: ${method} ${path} returned ${res.status}: ${await res.text()}`,
    );
  }
  return (await res.json()) as Record<string, unknown>;
}

async function signInAs(page: Page, bearer: string): Promise<void> {
  const url = new URL(process.env.PLATFORM_BASE_URL ?? "http://localhost:3000");
  await page.context().clearCookies();
  await page.context().addCookies([
    {
      name: ATLAS_JWT_COOKIE,
      value: bearer,
      domain: url.hostname,
      path: "/",
      httpOnly: true,
      secure: url.protocol === "https:",
      sameSite: "Lax",
    },
  ]);
}

async function expectRefusal(page: Page): Promise<void> {
  const notice = page.getByTestId("self-approval-refusal");
  await expect(notice).toContainText("A second person needs to approve this");
  await expect(notice).toContainText("Allow self-approval");
  await expect(notice.getByTestId("self-approval-settings")).toHaveAttribute(
    "href",
    "/settings#tenant",
  );
}

test.describe("#3210 — the Allow self-approval switch", () => {
  test.describe.configure({ mode: "serial" });

  let admin = "";
  let engineer = "";
  let exceptionID = "";
  let policyID = "";

  test.beforeAll(async () => {
    seedFromFixture("self-approval-setting");
    admin = await mintJWT(ADMIN, "admin");
    engineer = await mintJWT(ENGINEER, "grc_engineer");

    const scope = (
      await platform(admin, "POST", "/v1/framework-scopes", {
        framework_version_id: FV,
        name: SCOPE,
        predicate: { op: "true" },
      })
    ).framework_scope as { id: string };
    await platform(admin, "PATCH", `/v1/framework-scopes/${scope.id}/submit`);

    const exception = (
      await platform(admin, "POST", "/v1/exceptions", {
        control_id: CONTROL,
        justification: `#3210 e2e ${RUN}`,
        expires_at: new Date(Date.now() + 30 * 86_400_000).toISOString(),
      })
    ).exception as { id: string };
    exceptionID = exception.id;

    const policy = (
      await platform(admin, "POST", "/v1/policies", {
        title: `Self-approval policy ${RUN}`,
        version: "1.0",
        body_md: "Body.",
        owner_role: "grc_engineer",
        approver_role: "admin",
      })
    ).policy as { id: string };
    policyID = policy.id;
    await platform(admin, "PATCH", `/v1/policies/${policyID}/submit`);
  });

  test("with the setting off, each approval names it and links to it", async ({
    page,
  }) => {
    await signInAs(page, admin);

    await page.goto(`/exceptions/${exceptionID}`);
    await page.getByTestId("exception-approve").click();
    await page
      .getByTestId("exception-approve-confirm")
      .getByRole("button", { name: "Approve", exact: true })
      .click();
    await expectRefusal(page);

    await page.goto(`/policies/${policyID}`);
    await page.getByTestId("policy-action-approve").click();
    await page
      .getByTestId("policy-action-confirm")
      .getByRole("button", { name: "Approve", exact: true })
      .click();
    await expectRefusal(page);

    await page.goto(`/framework-scopes/${FV}`);
    await page.getByTestId("framework-scope-approve").click();
    await expectRefusal(page);
    // The route sweep never sees this state.
    expectNoSeriousAxe(
      await seriousAxeViolations(page),
      "/framework-scopes/[framework_version_id] self-approval refused",
    );
  });

  test("the admin turns it on, approves the scope and sees Self-approved", async ({
    page,
  }) => {
    await signInAs(page, admin);
    await page.goto(`/framework-scopes/${FV}`);
    await page.getByTestId("framework-scope-approve").click();
    await page.getByTestId("self-approval-settings").click();

    const box = page
      .getByTestId("settings-tenant-self-approval")
      .getByRole("checkbox", { name: "Allow self-approval" });
    await expect(box).not.toBeChecked();
    await expect(box).toBeEnabled();
    expectNoSeriousAxe(
      await seriousAxeViolations(page),
      "/settings Approvals control",
    );
    await box.click();
    await page.getByTestId("settings-tenant-self-approval-save").click();
    await expect(
      page.getByTestId("settings-tenant-self-approval-saved"),
    ).toHaveText("Self-approval is on.");
    await page.reload();
    await expect(box).toBeChecked();

    await page.goto(`/framework-scopes/${FV}`);
    await page.getByTestId("framework-scope-approve").click();
    const row = page.getByRole("row").filter({ hasText: SCOPE });
    await expect(row).toContainText("approved");
    await expect(row.getByTestId("framework-scope-self-approved")).toHaveText(
      "Self-approved",
    );
  });

  test("a failed read shows the value as unknown, not off", async ({
    page,
  }) => {
    await signInAs(page, admin);
    await page.route(`**/api/tenants/${TENANT}`, (route) =>
      route.fulfill({ status: 500, json: { error: "boom" } }),
    );
    await page.goto("/settings");
    const section = page.getByTestId("settings-tenant-self-approval");
    await expect(
      section.getByTestId("settings-tenant-self-approval-unknown"),
    ).toBeVisible({ timeout: 30_000 });
    await expect(section.getByRole("checkbox")).toHaveCount(0);
  });

  test("a save whose response is lost is re-read, so it never shows off while on", async ({
    page,
  }) => {
    await platform(admin, "PATCH", `/v1/tenants/${TENANT}`, {
      allow_self_approval: false,
    });
    await signInAs(page, admin);
    // The platform stores the change; the browser gets a 500.
    await page.route(`**/api/tenants/${TENANT}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.continue();
      await route.fetch();
      await route.fulfill({ status: 500, json: { error: "boom" } });
    });
    await page.goto("/settings");
    const section = page.getByTestId("settings-tenant-self-approval");
    const box = section.getByRole("checkbox", { name: "Allow self-approval" });
    await expect(box).not.toBeChecked();
    await box.click();
    await section.getByTestId("settings-tenant-self-approval-save").click();
    await expect(
      section.getByTestId("settings-tenant-self-approval-error"),
    ).toBeVisible();
    await expect(box).toBeChecked();
  });

  test("a grc_engineer has no switch and the platform refuses the write", async ({
    page,
  }) => {
    await signInAs(page, engineer);
    await page.goto("/settings");
    await expect(page.getByTestId("settings-section-sessions")).toBeVisible();
    await expect(page.getByTestId("settings-tenant-self-approval")).toHaveCount(
      0,
    );

    const res = await page.request.patch(`/api/tenants/${TENANT}`, {
      data: { allow_self_approval: false },
    });
    expect(res.status()).toBe(403);
    expect((await page.request.get(`/api/tenants/${TENANT}`)).status()).toBe(
      403,
    );
  });
});
