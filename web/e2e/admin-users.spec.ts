// Slice 479 — Playwright E2E for the /admin/users management page.
// Slice 527 — extended to drive the user + tenant DROPDOWNS that replaced
// the raw-UUID text inputs.
//
// Assertions are driven by page.route() mocking of the BFF proxies at
// /api/admin/users (+ /revoke), /api/admin/tenants (slice 527), and
// /api/me. We mock the BFF rather than seed real data because the
// slice-478 cross-tenant assign writes platform-global rows under the
// BYPASSRLS pool — not something the Playwright harness can clean up
// between specs (same rationale as admin-tenants.spec.ts). The Go
// integration tests (478) assert the real behaviour against Postgres.
//
// Coverage:
//   (a) super_admin shape: cross-tenant list renders the Tenant column,
//       the "Add me to a tenant" button appears, an assign via the user +
//       tenant DROPDOWNS refreshes the list (AC-1, AC-2, AC-4, AC-5).
//   (b) self-assign uses the tenant dropdown and surfaces the re-auth
//       notice with a re-login link (AC-4 / AC-6 / P0-479-3 — no auto-switch).
//   (c) revoke flow has a confirm step (AC-6, unchanged).
//   (d) authz-honest: tenant-admin shape shows NO Tenant column and NO
//       self-assign button; in the assign dialog the tenant field is
//       PINNED (read-only), NOT a cross-tenant chooser, and the tenants
//       BFF is never called (AC-3 / AC-7 / P0-527-1); an upstream 403 on
//       assign surfaces inline, not a dead button (AC-7).
//   (e) a11y: the assign dialog dropdowns + role fieldset are labelled
//       (AC-8).

import { expect, test } from "./fixtures";

const TENANT_A = "11111111-1111-4111-8111-111111111111";
const TENANT_B = "22222222-2222-4222-8222-222222222222";
const USER_1 = "aaaaaaaa-1111-4111-8111-111111111111";
const USER_2 = "bbbbbbbb-2222-4222-8222-222222222222";

const SUPER_ROW_1 = {
  id: USER_1,
  tenant_id: TENANT_A,
  email: "alpha@example.com",
  display_name: "Alpha User",
  status: "active",
  roles: ["admin"],
};
const SUPER_ROW_2 = {
  id: USER_2,
  tenant_id: TENANT_B,
  email: "bravo@example.com",
  display_name: "Bravo User",
  status: "active",
  roles: ["viewer"],
};
const USER_3 = "cccccccc-3333-4333-8333-333333333333";
const SUPER_ROW_A_ADMIN_2 = {
  id: USER_3,
  tenant_id: TENANT_A,
  email: "charlie@example.com",
  display_name: "Charlie User",
  status: "active",
  roles: ["admin"],
};
const SUPER_ROW_NEW = {
  id: USER_1,
  tenant_id: TENANT_B,
  email: "alpha@example.com",
  display_name: "Alpha User",
  status: "active",
  roles: ["grc_engineer"],
};

const WITHIN_ROW = {
  id: USER_1,
  email: "alpha@example.com",
  display_name: "Alpha User",
  status: "active",
  roles: ["admin"],
};

// mockMe stubs /api/me so the within-tenant revoke fallback (and the
// slice-527 pinned tenant field) has a session tenant. Harmless for the
// cross-tenant specs.
async function mockMe(page: import("@playwright/test").Page, tenantId: string) {
  await page.route("**/api/me", (route) =>
    route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ tenant_id: tenantId }),
    }),
  );
}

// mockTenants stubs the slice-527 tenant-dropdown BFF. Returns a counter
// so a spec can assert the route was (or was NOT) called — the
// tenant-admin path must NOT fetch the cross-tenant list (P0-527-1).
function mockTenants(page: import("@playwright/test").Page) {
  const calls = { count: 0 };
  void page.route("**/api/admin/tenants", async (route) => {
    calls.count++;
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        items: [
          {
            id: TENANT_A,
            name: "Tenant Alpha",
            slug: "tenant-alpha",
            is_bootstrap_tenant: true,
            created_at: "2026-05-22T00:00:00.000Z",
          },
          {
            id: TENANT_B,
            name: "Tenant Bravo",
            slug: "tenant-bravo",
            is_bootstrap_tenant: false,
            created_at: "2026-05-22T10:00:00.000Z",
          },
        ],
      }),
    });
  });
  return calls;
}

test.describe("admin users management page", () => {
  // #1764: these cases exercise the multi-tenant chrome (tenant column,
  // tenant field, self-assign), which appears only with two or more
  // tenants. Pin the tenant count so the shared DB's count is irrelevant;
  // the single-tenant variant lives in tenant-chrome.spec.ts.
  test.beforeEach(async ({ authedPage }) => {
    await authedPage.route("**/api/me/tenancy", (route) =>
      route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ tenant_count: 2, multi_tenant: true }),
      }),
    );
  });

  test("super_admin: lists cross-tenant users + supports assign", async ({
    authedPage,
  }) => {
    await mockMe(authedPage, TENANT_A);
    const tenantCalls = mockTenants(authedPage);
    let listCallCount = 0;
    await authedPage.route("**/api/admin/users", async (route) => {
      const req = route.request();
      if (req.method() === "GET") {
        listCallCount++;
        const items =
          listCallCount === 1
            ? [SUPER_ROW_1, SUPER_ROW_2]
            : [SUPER_ROW_1, SUPER_ROW_2, SUPER_ROW_NEW];
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ items, cross_tenant: true }),
        });
        return;
      }
      if (req.method() === "POST") {
        const body = req.postDataJSON() as {
          user_id?: string;
          tenant_id?: string;
          roles?: string[];
          self_assign?: boolean;
        };
        expect(body.user_id).toBe(USER_1);
        expect(body.tenant_id).toBe(TENANT_B);
        expect(body.roles).toContain("grc_engineer");
        expect(body.self_assign).toBeFalsy();
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            user_id: USER_1,
            tenant_id: TENANT_B,
            roles: ["grc_engineer"],
            idp_issuer: "urn:atlas:local",
            idp_subject: USER_1,
            membership_created: true,
          }),
        });
        return;
      }
      await route.continue();
    });

    await authedPage.goto("/admin/users");

    // Cross-tenant table renders with a Tenant column.
    await expect(authedPage.getByTestId("users-table")).toBeVisible();
    await expect(authedPage.getByTestId(`user-row-${USER_1}`)).toBeVisible();
    await expect(authedPage.getByTestId("users-table")).toContainText("Tenant");
    // Self-assign button is visible for a super_admin.
    await expect(authedPage.getByTestId("open-self-assign")).toBeVisible();

    // Open assign dialog, choose user + tenant from the DROPDOWNS, submit.
    await authedPage.getByTestId("open-assign-user").click();
    await expect(authedPage.getByTestId("assign-user-dialog")).toBeVisible();
    // The user dropdown is populated from the already-loaded list (AC-1).
    await authedPage.getByTestId("assign-user-select").selectOption(USER_1);
    // The tenant dropdown is populated from GET /api/admin/tenants (AC-2).
    await authedPage.getByTestId("assign-tenant-select").selectOption(TENANT_B);
    await authedPage.getByTestId("assign-role-grc_engineer").click();
    await authedPage.getByTestId("assign-user-submit").click();

    // After refetch the new membership row appears.
    await expect(authedPage.getByTestId("users-table")).toContainText(
      "grc_engineer",
    );
    // The tenant dropdown was populated from the BFF (super_admin path).
    expect(tenantCalls.count).toBeGreaterThan(0);
  });

  test("super_admin: self-assign surfaces the re-auth notice (no auto-switch)", async ({
    authedPage,
  }) => {
    await mockMe(authedPage, TENANT_A);
    mockTenants(authedPage);
    await authedPage.route("**/api/admin/users", async (route) => {
      const req = route.request();
      if (req.method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            items: [SUPER_ROW_1, SUPER_ROW_2],
            cross_tenant: true,
          }),
        });
        return;
      }
      if (req.method() === "POST") {
        const body = req.postDataJSON() as { self_assign?: boolean };
        expect(body.self_assign).toBe(true);
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            user_id: USER_1,
            tenant_id: TENANT_B,
            roles: ["admin"],
            idp_issuer: "urn:atlas:local",
            idp_subject: USER_1,
            membership_created: true,
          }),
        });
        return;
      }
      await route.continue();
    });

    await authedPage.goto("/admin/users");
    await authedPage.getByTestId("open-self-assign").click();

    const dialog = authedPage.getByTestId("assign-user-dialog");
    await expect(dialog).toBeVisible();
    // Self-assign hides the user dropdown (the caller is the target).
    await expect(authedPage.getByTestId("assign-user-select")).toHaveCount(0);

    // A super_admin self-assigning still picks the target tenant via the
    // dropdown.
    await authedPage.getByTestId("assign-tenant-select").selectOption(TENANT_B);
    await authedPage.getByTestId("assign-role-admin").click();
    await authedPage.getByTestId("assign-user-submit").click();

    // The re-auth notice surfaces (AC-4); it links to the re-login flow.
    await expect(authedPage.getByTestId("reauth-notice")).toBeVisible();
    await expect(authedPage.getByTestId("reauth-tenant-id")).toContainText(
      TENANT_B,
    );
    await expect(authedPage.getByTestId("reauth-relogin-link")).toHaveAttribute(
      "href",
      "/login?from=/admin/users",
    );
  });

  test("super_admin: revoke has a confirm step", async ({ authedPage }) => {
    await mockMe(authedPage, TENANT_A);
    await authedPage.route("**/api/admin/users", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            items: [SUPER_ROW_1, SUPER_ROW_2],
            cross_tenant: true,
          }),
        });
        return;
      }
      await route.continue();
    });
    await authedPage.route("**/api/admin/users/revoke", async (route) => {
      const body = route.request().postDataJSON() as {
        user_id?: string;
        tenant_id?: string;
      };
      expect(body.user_id).toBe(USER_2);
      expect(body.tenant_id).toBe(TENANT_B);
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ ok: true }),
      });
    });

    await authedPage.goto("/admin/users");
    await authedPage.getByTestId(`user-actions-${USER_2}`).click();
    await authedPage.getByTestId(`revoke-user-${USER_2}`).click();

    // The confirm dialog appears before any network call.
    await expect(authedPage.getByTestId("revoke-confirm-dialog")).toBeVisible();
    await authedPage.getByTestId("revoke-confirm-submit").click();
    // After success the dialog closes.
    await expect(authedPage.getByTestId("revoke-confirm-dialog")).toBeHidden();
  });

  for (const [outcome, notice] of [
    ["ended", "Removing the membership ended it"],
    ["held_no_sign_in", "the grant kept"],
  ]) {
    test(`removing a membership reports super_admin_grant ${outcome} (#3288)`, async ({
      authedPage,
    }) => {
      await mockMe(authedPage, TENANT_A);
      await authedPage.route("**/api/admin/users", async (route) => {
        if (route.request().method() === "GET") {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              items: [SUPER_ROW_1, SUPER_ROW_2],
              cross_tenant: true,
            }),
          });
          return;
        }
        await route.continue();
      });
      await authedPage.route("**/api/admin/users/revoke", async (route) => {
        expect(route.request().postDataJSON()).toMatchObject({
          remove_membership: true,
        });
        await route.fulfill({
          json: { ok: true, super_admin_grant: outcome },
        });
      });

      await authedPage.goto("/admin/users");
      await authedPage.getByTestId(`user-actions-${USER_2}`).click();
      await authedPage.getByTestId(`revoke-user-${USER_2}`).click();

      // The confirm dialog appears before any network call.
      await expect(
        authedPage.getByTestId("revoke-confirm-dialog"),
      ).toBeVisible();
      await authedPage.getByTestId("revoke-remove-membership").click();
      await authedPage.getByTestId("revoke-confirm-submit").click();
      // After success the dialog closes.
      await expect(
        authedPage.getByTestId("revoke-confirm-dialog"),
      ).toBeHidden();
      await expect(
        authedPage.getByTestId("super-admin-grant-notice"),
      ).toContainText(notice);
    });
  }

  for (const [outcome, notice] of [
    ["not_restored", "did not bring the grant back"],
    ["restored", "made the grant active again"],
    ["held_no_sign_in", "but it still can\u2019t sign in"],
  ]) {
    test(`re-adding an account reports super_admin_grant ${outcome} (#3288)`, async ({
      authedPage,
    }) => {
      await mockMe(authedPage, TENANT_A);
      await authedPage.route("**/api/admin/tenants", async (route) => {
        await route.fulfill({
          json: { items: [{ id: TENANT_A, name: "Tenant A" }] },
        });
      });
      await authedPage.route("**/api/admin/users", async (route) => {
        if (route.request().method() === "GET") {
          await route.fulfill({
            json: { items: [WITHIN_ROW], cross_tenant: false },
          });
          return;
        }
        await route.fulfill({
          json: {
            user_id: USER_1,
            tenant_id: TENANT_A,
            roles: ["viewer"],
            membership_created: false,
            super_admin_grant: outcome,
          },
        });
      });

      await authedPage.goto("/admin/users");
      await authedPage.getByTestId("open-assign-user").click();
      await authedPage.getByTestId("assign-user-select").selectOption(USER_1);
      await authedPage.getByTestId("assign-role-viewer").click();
      await authedPage.getByTestId("assign-user-submit").click();
      await expect(
        authedPage.getByTestId("super-admin-grant-notice"),
      ).toContainText(notice);
    });
  }

  // #3458: the dialog can open before the session tenant has resolved. The
  // pinned tenant it then shows must be the one it posts.
  test("assign dialog opened before the session tenant resolves posts the pinned tenant (#3458)", async ({
    authedPage,
  }) => {
    let resolveMe!: () => void;
    const meHeld = new Promise<void>((resolve) => (resolveMe = resolve));
    await authedPage.route("**/api/me", async (route) => {
      await meHeld;
      await route.fulfill({ json: { tenant_id: TENANT_A } });
    });
    await authedPage.route("**/api/admin/users", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          json: { items: [WITHIN_ROW], cross_tenant: false },
        });
        return;
      }
      await route.fulfill({
        json: { user_id: USER_1, tenant_id: TENANT_A, roles: ["viewer"] },
      });
    });

    await authedPage.goto("/admin/users");
    await authedPage.getByTestId("open-assign-user").click();
    await expect(
      authedPage.getByTestId("assign-tenant-unresolved"),
    ).toBeVisible();
    resolveMe();
    await expect(authedPage.getByTestId("assign-tenant-pinned")).toHaveValue(
      TENANT_A,
    );

    await authedPage.getByTestId("assign-user-select").selectOption(USER_1);
    await authedPage.getByTestId("assign-role-viewer").click();
    const posted = authedPage.waitForRequest(
      (req) =>
        req.method() === "POST" && req.url().endsWith("/api/admin/users"),
    );
    await authedPage.getByTestId("assign-user-submit").click();
    expect((await posted).postDataJSON()).toMatchObject({
      tenant_id: TENANT_A,
    });
  });

  // #3461: a dialog opened before the user list loads shows the pinned tenant
  // (the response has not yet said the actor is a super admin). When the list
  // arrives cross-tenant, the chooser must start empty.
  test("super_admin: the tenant chooser is empty when the dialog opens before the user list loads (#3461)", async ({
    authedPage,
  }) => {
    let releaseList!: () => void;
    const listHeld = new Promise<void>((resolve) => (releaseList = resolve));
    await mockMe(authedPage, TENANT_A);
    mockTenants(authedPage);
    await authedPage.route("**/api/admin/users", async (route) => {
      await listHeld;
      await route.fulfill({
        json: { items: [SUPER_ROW_1, SUPER_ROW_2], cross_tenant: true },
      });
    });

    await authedPage.goto("/admin/users");
    await authedPage.getByTestId("open-assign-user").click();
    await expect(authedPage.getByTestId("assign-tenant-pinned")).toHaveValue(
      TENANT_A,
    );
    // Reopen: the session tenant is now known at the moment of opening, which
    // is when a seed from it would fill the chooser.
    await authedPage.keyboard.press("Escape");
    await expect(authedPage.getByTestId("assign-user-dialog")).toBeHidden();
    await authedPage.getByTestId("open-assign-user").click();
    await expect(authedPage.getByTestId("assign-tenant-pinned")).toHaveValue(
      TENANT_A,
    );
    releaseList();

    // Wait for the tenant options: until they load, a preselected tenant has
    // no matching option and the select reads as empty.
    const chooser = authedPage.getByTestId("assign-tenant-select");
    await expect(chooser.locator(`option[value="${TENANT_A}"]`)).toBeAttached();
    await expect(chooser).toHaveValue("");
  });

  // #3461: without a session tenant a tenant admin has nothing to post. The
  // dialog must say so and offer a retry, not "resolving" for ever.
  for (const [name, bad, reason] of [
    [
      "fails",
      { status: 500, json: { error: "session lookup failed" } },
      "500 Internal Server Error",
    ],
    ["names no tenant", { json: {} }, "the response named no tenant"],
  ] as const) {
    test(`assign dialog shows an error and a retry when /api/me ${name} (#3461)`, async ({
      authedPage,
    }) => {
      let meWorks = false;
      // Replaced before the retry click, so that request stays in flight.
      let answer = Promise.resolve();
      await authedPage.route("**/api/me", async (route) => {
        await answer;
        await route.fulfill(meWorks ? { json: { tenant_id: TENANT_A } } : bad);
      });
      await authedPage.route("**/api/admin/users", async (route) => {
        await route.fulfill({
          json: { items: [WITHIN_ROW], cross_tenant: false },
        });
      });

      await authedPage.goto("/admin/users");
      await authedPage.getByTestId("open-assign-user").click();

      const failed = authedPage.getByTestId("assign-tenant-error");
      const retry = authedPage.getByTestId("assign-tenant-retry");
      await expect(failed).toContainText(reason);
      await expect(
        authedPage.getByTestId("assign-tenant-unresolved"),
      ).toHaveCount(0);
      await expect(authedPage.getByTestId("assign-user-submit")).toBeDisabled();
      // Enabled means the client's own retry is over.
      await expect(retry).toBeEnabled();

      // While the retry runs, the button stays, disabled, with the focus.
      const message = failed.getByText("Could not look up your session tenant");
      const firstMessage = (await message.elementHandle())!;
      let release!: () => void;
      answer = new Promise<void>((resolve) => (release = resolve));
      await retry.focus();
      await authedPage.keyboard.press("Enter");
      await expect(retry).toBeDisabled();
      await expect(retry).toBeFocused();
      await expect(failed).toContainText(reason);
      // Nothing has settled, so the alert is the same node: starting a
      // retry announces nothing.
      expect(await firstMessage.evaluate((node) => node.isConnected)).toBe(
        true,
      );

      // A retry that fails again leaves the focus where it was.
      release();
      await expect(retry).toBeEnabled();
      await expect(retry).toBeFocused();
      // #3483: the same text again is a new alert node, so it is announced
      // again.
      await expect
        .poll(() => firstMessage.evaluate((node) => node.isConnected))
        .toBe(false);
      await expect(message).toHaveRole("alert");
      await expect(message).toContainText(reason);

      meWorks = true;
      await authedPage.keyboard.press("Enter");
      await expect(authedPage.getByTestId("assign-tenant-pinned")).toHaveValue(
        TENANT_A,
      );
      await expect(failed).toHaveCount(0);
      await expect(authedPage.getByTestId("assign-user-submit")).toBeEnabled();
    });
  }

  // #3483: the client retries a failed lookup once on its own. The first
  // failure is not yet an answer.
  test("assign dialog shows no error while the client's own retry of /api/me runs (#3483)", async ({
    authedPage,
  }) => {
    let calls = 0;
    let release!: () => void;
    const held = new Promise<void>((resolve) => (release = resolve));
    await authedPage.route("**/api/me", async (route) => {
      calls++;
      if (calls === 1) {
        await route.fulfill({ status: 500, json: {} });
        return;
      }
      await held;
      await route.fulfill({ json: { tenant_id: TENANT_A } });
    });
    await authedPage.route("**/api/admin/users", async (route) => {
      await route.fulfill({
        json: { items: [WITHIN_ROW], cross_tenant: false },
      });
    });

    await authedPage.goto("/admin/users");
    await authedPage.getByTestId("open-assign-user").click();
    // The second request means the first failure has been handled.
    await expect.poll(() => calls).toBe(2);
    await expect(
      authedPage.getByTestId("assign-tenant-unresolved"),
    ).toBeVisible();
    await expect(authedPage.getByTestId("assign-tenant-error")).toHaveCount(0);

    release();
    await expect(authedPage.getByTestId("assign-tenant-pinned")).toHaveValue(
      TENANT_A,
    );
  });

  // #3483: the lookup outlives the page, so its failure must reach the page
  // that is showing when it lands.
  test("assign dialog shows a /api/me failure that lands after leaving and coming back (#3483)", async ({
    authedPage,
  }) => {
    let calls = 0;
    let release!: () => void;
    let held = new Promise<void>((resolve) => (release = resolve));
    let meWorks = false;
    await authedPage.route("**/api/me", async (route) => {
      calls++;
      if (calls > 1) await held;
      await route.fulfill(
        meWorks ? { json: { tenant_id: TENANT_A } } : { status: 500, json: {} },
      );
    });
    await authedPage.route("**/api/admin/users", async (route) => {
      await route.fulfill({
        json: { items: [WITHIN_ROW], cross_tenant: false },
      });
    });

    await authedPage.goto("/admin/users");
    await expect.poll(() => calls).toBe(2);
    // In-app navigation both ways, so the query cache and the request in
    // flight survive.
    await authedPage.locator('a[href="/admin"]').first().click();
    await expect(authedPage.getByTestId("admin-users-page")).toHaveCount(0);
    await authedPage.goBack();
    await authedPage.getByTestId("open-assign-user").click();
    await expect(
      authedPage.getByTestId("assign-tenant-unresolved"),
    ).toBeVisible();

    release();
    const failed = authedPage.getByTestId("assign-tenant-error");
    const retry = authedPage.getByTestId("assign-tenant-retry");
    await expect(failed).toContainText("500 Internal Server Error");
    await expect(retry).toBeEnabled();
    // Still the one lookup: nothing reloaded or started another.
    expect(calls).toBe(2);

    // A retry from here keeps the button and the focus on it.
    held = new Promise<void>((resolve) => (release = resolve));
    meWorks = true;
    await retry.focus();
    await authedPage.keyboard.press("Enter");
    await expect(retry).toBeDisabled();
    await expect(retry).toBeFocused();
    await expect(failed).toContainText("500 Internal Server Error");
    release();
    await expect(authedPage.getByTestId("assign-tenant-pinned")).toHaveValue(
      TENANT_A,
    );
  });

  // #3483: a tenant switch resets the lookup. The failure it had belongs to
  // the old tenant and must not show while the new one is being looked up.
  for (const [name, recovers] of [
    ["a lookup that then worked", true],
    ["a lookup still failing", false],
  ] as const) {
    test(`assign dialog drops the error of ${name} on a tenant switch (#3483)`, async ({
      authedPage,
    }) => {
      let calls = 0;
      let meWorks = false;
      let held = Promise.resolve();
      await authedPage.route("**/api/me", async (route) => {
        calls++;
        await held;
        await route.fulfill(
          meWorks
            ? { json: { tenant_id: TENANT_A } }
            : { status: 500, json: {} },
        );
      });
      await authedPage.route("**/api/admin/users", async (route) => {
        await route.fulfill({
          json: { items: [WITHIN_ROW], cross_tenant: false },
        });
      });

      await authedPage.goto("/admin/users");
      await authedPage.getByTestId("open-assign-user").click();
      const failed = authedPage.getByTestId("assign-tenant-error");
      const retry = authedPage.getByTestId("assign-tenant-retry");
      const pinned = authedPage.getByTestId("assign-tenant-pinned");
      await expect(retry).toBeEnabled();
      if (recovers) {
        meWorks = true;
        await retry.click();
        await expect(pinned).toHaveValue(TENANT_A);
      }

      // What another tab posts after switching tenant.
      let release!: () => void;
      held = new Promise<void>((resolve) => (release = resolve));
      const before = calls;
      await authedPage.evaluate(() =>
        new BroadcastChannel("atlas-tenant").postMessage({
          type: "tenant-switched",
          targetTenantId: "another-tenant",
          ts: Date.now(),
        }),
      );
      await expect.poll(() => calls).toBe(before + 1);
      await expect(
        authedPage.getByTestId("assign-tenant-unresolved"),
      ).toBeVisible();
      await expect(failed).toHaveCount(0);

      meWorks = true;
      release();
      await expect(pinned).toHaveValue(TENANT_A);
    });
  }

  // #1953: the revoke dialog lists the user's still-live minted keys. It
  // never revokes them on its own: a key goes only on a confirmed click.
  test("revoke dialog lists the user's live minted keys and never auto-revokes", async ({
    authedPage,
  }) => {
    const KEY_1 = "key_cccccccc-1111-4111-8111-111111111111";
    const KEY_2 = "key_dddddddd-2222-4222-8222-222222222222";
    await mockMe(authedPage, TENANT_A);
    await authedPage.route("**/api/admin/users", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        // A second Tenant A admin, so USER_1 is not the last one and
        // "Revoke roles" is offered (#2090).
        body: JSON.stringify({
          items: [SUPER_ROW_1, SUPER_ROW_2, SUPER_ROW_A_ADMIN_2],
          cross_tenant: true,
        }),
      });
    });
    const listed: string[] = [];
    let live = [
      {
        id: KEY_1,
        tenant_id: TENANT_A,
        scope_predicate: "",
        allowed_kinds: [],
        last4: "aaaa",
        issued_at: "2026-11-01T00:00:00Z",
        last_used_at: "2026-11-13T10:00:00Z",
        expires_at: "2027-11-01T00:00:00Z",
        is_admin: false,
        is_approver: false,
        owner_roles: [],
        minted_by: USER_1,
      },
      {
        id: KEY_2,
        tenant_id: TENANT_A,
        scope_predicate: "env == 'prod'",
        allowed_kinds: ["aws.iam.user"],
        last4: "bbbb",
        issued_at: "2026-11-02T00:00:00Z",
        is_admin: false,
        is_approver: false,
        owner_roles: [],
        minted_by: USER_1,
      },
    ];
    await authedPage.route("**/api/admin/credentials?*", async (route) => {
      listed.push(
        new URL(route.request().url()).searchParams.get("minted_by") ?? "",
      );
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ items: live }),
      });
    });
    const revoked: string[] = [];
    await authedPage.route(
      "**/api/admin/credentials/*/revoke",
      async (route) => {
        const id = decodeURIComponent(
          route.request().url().split("/").at(-2) ?? "",
        );
        revoked.push(id);
        live = live.filter((k) => k.id !== id);
        await route.fulfill({ status: 204, body: "" });
      },
    );

    await authedPage.goto("/admin/users");
    await authedPage.getByTestId(`user-actions-${USER_1}`).click();
    await authedPage.getByTestId(`revoke-user-${USER_1}`).click();
    const warning = authedPage.getByTestId("minted-keys-warning");
    await expect(warning).toBeVisible();
    await expect(warning).toContainText(
      "2 API keys this user minted stay live",
    );
    await expect(authedPage.getByTestId(`minted-key-${KEY_2}`)).toContainText(
      "env == 'prod'",
    );
    expect(listed).toContain(USER_1);

    // A per-key revoke needs its own confirmation.
    await authedPage.getByTestId(`minted-key-revoke-${KEY_1}`).click();
    expect(revoked).toEqual([]);
    await authedPage.getByTestId(`minted-key-revoke-confirm-${KEY_1}`).click();
    await expect(authedPage.getByTestId(`minted-key-${KEY_1}`)).toBeHidden();
    expect(revoked).toEqual([KEY_1]);

    // "Revoke all" asks first.
    await authedPage.getByTestId("minted-keys-revoke-all").click();
    expect(revoked).toEqual([KEY_1]);
    await authedPage.getByTestId("minted-keys-revoke-all-confirm").click();
    await expect(authedPage.getByTestId("minted-keys-none")).toBeVisible();
    expect(revoked).toEqual([KEY_1, KEY_2]);
  });

  // #2090: a tenant's only admin is not offered "Revoke roles"; the row
  // menu shows the item disabled with its reason as readable text, and
  // the Admin badge is not in the destructive tone.
  test("tenant with one admin: Revoke roles is withheld from that admin, with the reason", async ({
    authedPage,
  }) => {
    await mockMe(authedPage, TENANT_A);
    await authedPage.route("**/api/admin/users", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ items: [WITHIN_ROW] }),
      });
    });
    let revokeCalls = 0;
    await authedPage.route("**/api/admin/users/revoke", async (route) => {
      revokeCalls++;
      await route.fulfill({ status: 204, body: "" });
    });

    await authedPage.goto("/admin/users");
    const trigger = authedPage.getByTestId(`user-actions-${USER_1}`);
    await expect(trigger).toHaveAttribute("aria-haspopup", "menu");
    await trigger.click();

    const item = authedPage.getByTestId(`revoke-user-${USER_1}`);
    await expect(item).toBeVisible();
    await expect(item).toHaveAttribute("aria-disabled", "true");
    await expect(
      authedPage.getByTestId(`revoke-user-${USER_1}-reason`),
    ).toHaveText(
      "This is the tenant's only active admin. Assign admin to someone else first.",
    );
    // The reason is part of the item's accessible name, not only a tooltip.
    await expect(
      authedPage.getByRole("menuitem", { name: /only active admin/ }),
    ).toBeVisible();

    await item.click({ force: true });
    await expect(authedPage.getByTestId("revoke-confirm-dialog")).toHaveCount(
      0,
    );
    expect(revokeCalls).toBe(0);

    // Esc closes the menu and returns focus to its trigger.
    await authedPage.keyboard.press("Escape");
    await expect(item).toBeHidden();
    await expect(trigger).toBeFocused();

    // The Admin badge is a category tone, not destructive.
    const badge = authedPage
      .getByTestId(`user-row-${USER_1}`)
      .getByTestId("role-badge-admin");
    await expect(badge).toBeVisible();
    await expect(badge).not.toHaveClass(/(^|\s)text-destructive(\s|$)/);
  });

  test("revoke dialog: a user in another tenant gets a pointer, not a list", async ({
    authedPage,
  }) => {
    await mockMe(authedPage, TENANT_A);
    await authedPage.route("**/api/admin/users", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          items: [SUPER_ROW_1, SUPER_ROW_2],
          cross_tenant: true,
        }),
      });
    });
    let credCalls = 0;
    await authedPage.route("**/api/admin/credentials**", async (route) => {
      credCalls++;
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ items: [] }),
      });
    });

    await authedPage.goto("/admin/users");
    await authedPage.getByTestId(`user-actions-${USER_2}`).click();
    await authedPage.getByTestId(`revoke-user-${USER_2}`).click();
    await expect(
      authedPage.getByTestId("minted-keys-other-tenant"),
    ).toContainText(TENANT_B);
    expect(credCalls).toBe(0);
  });

  test("authz-honest: tenant-admin sees no cross-tenant controls", async ({
    authedPage,
  }) => {
    await mockMe(authedPage, TENANT_A);
    const tenantCalls = mockTenants(authedPage);
    await authedPage.route("**/api/admin/users", async (route) => {
      if (route.request().method() === "GET") {
        // Within-tenant shape: no tenant_id on rows, cross_tenant=false.
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            items: [WITHIN_ROW],
            cross_tenant: false,
          }),
        });
        return;
      }
      await route.continue();
    });

    await authedPage.goto("/admin/users");
    await expect(authedPage.getByTestId("users-table")).toBeVisible();
    // No self-assign (cross-tenant) control for a tenant-admin (P0-479-2).
    await expect(authedPage.getByTestId("open-self-assign")).toHaveCount(0);
    // The within-tenant table has no Tenant column.
    await expect(authedPage.getByTestId("users-table")).not.toContainText(
      "Tenant",
    );

    // Slice 527 (P0-527-1): in the assign dialog the tenant field is
    // PINNED (read-only) to the session tenant, NOT a cross-tenant chooser.
    await authedPage.getByTestId("open-assign-user").click();
    await expect(authedPage.getByTestId("assign-user-dialog")).toBeVisible();
    await expect(authedPage.getByTestId("assign-tenant-pinned")).toBeVisible();
    await expect(authedPage.getByTestId("assign-tenant-pinned")).toHaveValue(
      TENANT_A,
    );
    // There is NO tenant chooser dropdown for a tenant-admin.
    await expect(authedPage.getByTestId("assign-tenant-select")).toHaveCount(0);
    // And the cross-tenant tenants BFF was never called — the tenant-admin's
    // browser never receives the other-tenant names (STRIDE-I closed at the
    // fetch boundary).
    expect(tenantCalls.count).toBe(0);
  });

  test("authz-honest: an upstream 403 on assign surfaces inline (AC-7)", async ({
    authedPage,
  }) => {
    await mockMe(authedPage, TENANT_A);
    mockTenants(authedPage);
    await authedPage.route("**/api/admin/users", async (route) => {
      const req = route.request();
      if (req.method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            items: [SUPER_ROW_1],
            cross_tenant: true,
          }),
        });
        return;
      }
      if (req.method() === "POST") {
        await route.fulfill({
          status: 403,
          contentType: "application/json",
          body: JSON.stringify({
            error: "cross-tenant assignment requires super_admin",
          }),
        });
        return;
      }
      await route.continue();
    });

    await authedPage.goto("/admin/users");
    await authedPage.getByTestId("open-assign-user").click();
    await authedPage.getByTestId("assign-user-select").selectOption(USER_1);
    await authedPage.getByTestId("assign-tenant-select").selectOption(TENANT_B);
    await authedPage.getByTestId("assign-role-viewer").click();
    await authedPage.getByTestId("assign-user-submit").click();

    // The 403 message renders inline — not a silent failure / dead button.
    await expect(authedPage.getByTestId("assign-user-error")).toBeVisible();
    await expect(authedPage.getByTestId("assign-user-error")).toContainText(
      "super_admin",
    );
  });

  test("a11y: assign dialog dropdowns + role fieldset are labelled (AC-8)", async ({
    authedPage,
  }) => {
    await mockMe(authedPage, TENANT_A);
    mockTenants(authedPage);
    await authedPage.route("**/api/admin/users", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            items: [SUPER_ROW_1],
            cross_tenant: true,
          }),
        });
        return;
      }
      await route.continue();
    });

    await authedPage.goto("/admin/users");
    await authedPage.getByTestId("open-assign-user").click();

    // Inputs are associated with their <label htmlFor=...>.
    await expect(
      authedPage.locator('label[for="assign-user-id"]'),
    ).toBeVisible();
    await expect(
      authedPage.locator('label[for="assign-tenant-id"]'),
    ).toBeVisible();
    // The role group is a fieldset with a legend.
    await expect(authedPage.locator("fieldset legend")).toContainText("Roles");
    // Each role checkbox has its own label.
    await expect(
      authedPage.locator('label[for="assign-role-admin"]'),
    ).toBeVisible();
  });
});
