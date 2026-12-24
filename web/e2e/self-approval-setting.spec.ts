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
// #3243 adds: a risk acceptance refusal names the setting too; a return to
// Settings shows no cached value; a read in flight cannot undo a save; and a
// super admin with no role in the tenant uses both settings.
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
// A member of the tenant with no user_roles row (#3243).
const SUPER = "44444444-4444-4444-4444-444444443212";
const CONTROL = "00000000-0000-0000-0000-3210c000c001";
const FV = "e2e32100-0000-0000-0000-0000000f0002";
const RUN = Date.now().toString(36);
const SCOPE = `Whole company (self-approval-3210 ${RUN})`;

function atlasBaseURL(): string {
  return process.env.ATLAS_HTTP_URL ?? "http://localhost:8080";
}

async function mintJWT(
  user: string,
  roles: string[],
  superAdmin = false,
): Promise<string> {
  const url = `${atlasBaseURL()}/v1/test/issue-jwt`;
  const res = await fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      tenant_id: TENANT,
      user_id: `user:${user}`,
      roles,
      super_admin: superAdmin,
      // Changing Allow self-approval takes a web-app sign-in.
      web_sign_in: true,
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

// In-app navigation: a full load would drop the query cache.
async function follow(page: Page, link: string): Promise<void> {
  await page
    .getByTestId("sidebar-desktop")
    .getByRole("link", { name: link, exact: true })
    .click();
}

/**
 * Holds the next GET of the tenant. `arrived` resolves once the platform has
 * answered it; `release` hands that (by then old) answer to the page.
 */
async function holdNextRead(page: Page) {
  let release = () => {};
  let arrive = () => {};
  const released = new Promise<void>((r) => (release = r));
  const arrived = new Promise<void>((r) => (arrive = r));
  let held = false;
  await page.route(`**/api/tenants/${TENANT}`, async (route) => {
    if (held || route.request().method() !== "GET") return route.fallback();
    held = true;
    const response = await route.fetch();
    arrive();
    await released;
    // The page may have cancelled the request by now.
    await route.fulfill({ response }).catch(() => {});
  });
  return { arrived, release };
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
  let riskID = "";

  test.beforeAll(async () => {
    seedFromFixture("self-approval-setting");
    admin = await mintJWT(ADMIN, ["admin"]);
    engineer = await mintJWT(ENGINEER, ["grc_engineer"]);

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

    const risk = (
      await platform(admin, "POST", "/v1/risks", {
        title: `Self-approval risk ${RUN}`,
        category: "operational",
        methodology: "nist_800_30",
        inherent_score: { likelihood: 2, impact: 3 },
      })
    ).risk as { id: string };
    riskID = risk.id;
    await platform(admin, "PATCH", `/v1/risks/${riskID}/acceptance/propose`, {
      justification: "#3243 e2e",
      proposed_until: new Date(Date.now() + 90 * 86_400_000)
        .toISOString()
        .slice(0, 10),
    });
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

    await page.goto(`/risks/${riskID}/acceptance/approve`);
    // The date is prefilled once the risk loads; submitting first sends nothing.
    await expect(page.getByTestId("risk-acceptance-until")).not.toHaveValue("");
    await page.getByTestId("risk-acceptance-submit").click();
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
    // Only a second read can leave nothing to save: the tick alone would not.
    await expect(
      section.getByTestId("settings-tenant-self-approval-save"),
    ).toBeDisabled();
  });

  test("returning to Settings shows no cached value while it is read again", async ({
    page,
  }) => {
    await platform(admin, "PATCH", `/v1/tenants/${TENANT}`, {
      allow_self_approval: false,
      bundle_gate_mode: "strict",
    });
    await signInAs(page, admin);
    await page.goto("/settings");
    const approvals = page.getByTestId("settings-tenant-self-approval");
    const gate = page.getByTestId("settings-tenant-gate-policy");
    await expect(approvals.getByRole("checkbox")).not.toBeChecked();
    await expect(gate.getByRole("combobox")).toHaveValue("strict");

    await follow(page, "Dashboard");
    await expect(page).toHaveURL(/\/dashboard/);
    // Someone else changes both while this page is away.
    await platform(admin, "PATCH", `/v1/tenants/${TENANT}`, {
      allow_self_approval: true,
      bundle_gate_mode: "advisory",
    });
    let release = () => {};
    const released = new Promise<void>((r) => (release = r));
    await page.route(`**/api/tenants/${TENANT}`, async (route) => {
      await released;
      await route.fallback();
    });
    await follow(page, "Settings");

    await expect(
      approvals.getByTestId("settings-tenant-self-approval-loading"),
    ).toBeVisible();
    await expect(
      gate.getByTestId("settings-tenant-gate-policy-loading"),
    ).toBeVisible();
    await expect(approvals.getByRole("checkbox")).toHaveCount(0);
    await expect(gate.getByRole("combobox")).toHaveCount(0);

    release();
    await expect(approvals.getByRole("checkbox")).toBeChecked();
    await expect(gate.getByRole("combobox")).toHaveValue("advisory");
  });

  test("focus reads the settings again, except under an unsaved edit", async ({
    page,
  }) => {
    const set = (allow_self_approval: boolean, bundle_gate_mode: string) =>
      platform(admin, "PATCH", `/v1/tenants/${TENANT}`, {
        allow_self_approval,
        bundle_gate_mode,
      });
    // What TanStack Query listens for when the tab gets focus again.
    const focus = () =>
      page.evaluate(() => {
        window.dispatchEvent(new Event("visibilitychange"));
      });
    await set(false, "strict");
    await signInAs(page, admin);
    await page.goto("/settings");
    const approvals = page.getByTestId("settings-tenant-self-approval");
    const box = approvals.getByRole("checkbox", {
      name: "Allow self-approval",
    });
    const gate = page
      .getByTestId("settings-tenant-gate-policy")
      .getByRole("combobox");
    await expect(box).not.toBeChecked();
    await expect(gate).toHaveValue("strict");

    // Another admin changes both.
    await set(true, "advisory");
    await focus();
    await expect(box).toBeChecked();
    await expect(gate).toHaveValue("advisory");

    // An unsaved edit to one is kept; the other is still read.
    await box.click();
    await expect(box).not.toBeChecked();
    await set(true, "strict");
    let reads = 0;
    page.on("request", (r) => {
      if (r.method() !== "GET") return;
      if (r.url().endsWith(`/api/tenants/${TENANT}`)) reads += 1;
    });
    await focus();
    await expect(gate).toHaveValue("strict");
    await expect(box).not.toBeChecked();
    // Each setting reads for itself: only the gate policy did.
    expect(reads).toBe(1);
    await expect(
      approvals.getByTestId("settings-tenant-self-approval-save"),
    ).toBeEnabled();

    // Put back, it is no longer an edit.
    await box.click();
    await expect(box).toBeChecked();
    await set(false, "strict");
    await focus();
    await expect(box).not.toBeChecked();
  });

  test("a read that started before a save finished cannot undo it", async ({
    page,
  }) => {
    await platform(admin, "PATCH", `/v1/tenants/${TENANT}`, {
      allow_self_approval: false,
    });
    await signInAs(page, admin);
    let send = () => {};
    const sent = new Promise<void>((r) => (send = r));
    await page.route(`**/api/tenants/${TENANT}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      await sent;
      await route.fallback();
    });
    await page.goto("/settings");
    const section = page.getByTestId("settings-tenant-self-approval");
    const box = section.getByRole("checkbox", { name: "Allow self-approval" });
    await box.click();
    await section.getByTestId("settings-tenant-self-approval-save").click();

    // Leave and return while the save is pending: the new read sees "off".
    await follow(page, "Dashboard");
    await expect(page).toHaveURL(/\/dashboard/);
    const read = await holdNextRead(page);
    await follow(page, "Settings");
    await read.arrived;

    const saved = page.waitForResponse(
      (r) => r.request().method() === "PATCH" && r.url().includes(TENANT),
    );
    send();
    await saved;
    await expect(box).toBeChecked();
    read.release();
    // Give the old answer time to land, if anything would take it.
    await page.waitForTimeout(1_000);
    await expect(box).toBeChecked();
  });

  test("a super admin with no role in the tenant uses both settings", async ({
    page,
  }) => {
    await platform(admin, "PATCH", `/v1/tenants/${TENANT}`, {
      allow_self_approval: false,
      bundle_gate_mode: "strict",
    });
    const superAdmin = await mintJWT(SUPER, [], true);
    const me = await platform(superAdmin, "GET", "/v1/me");
    expect(me.roles).toEqual([]);
    expect(me.is_admin).toBe(true);

    await signInAs(page, superAdmin);
    await page.goto("/settings");
    const approvals = page.getByTestId("settings-tenant-self-approval");
    const box = approvals.getByRole("checkbox", {
      name: "Allow self-approval",
    });
    await box.click();
    await approvals.getByTestId("settings-tenant-self-approval-save").click();
    await expect(
      approvals.getByTestId("settings-tenant-self-approval-saved"),
    ).toHaveText("Self-approval is on.");

    const gate = page.getByTestId("settings-tenant-gate-policy");
    await gate.getByRole("combobox").selectOption("advisory");
    await gate.getByTestId("settings-tenant-gate-policy-save").click();
    await expect(
      gate.getByTestId("settings-tenant-gate-policy-saved"),
    ).toContainText("advisory");

    await page.reload();
    await expect(box).toBeChecked();
    await expect(gate.getByRole("combobox")).toHaveValue("advisory");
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
