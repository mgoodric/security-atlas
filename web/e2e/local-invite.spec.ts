// #3225 — a second person joins with a link and a local password, against
// the real platform, with no identity provider.
//
//   1. An admin submits a framework scope (through the platform API), then
//      invites a second person from Admin › Users and copies the link.
//   2. The second person opens the link in a browser with no session, sets a
//      password and is signed in; they approve the admin's scope. The tenant
//      has Allow self-approval off, so only a second person can.
//   3. The used link then gives the plain refusal.
//
// The tenant, its admin and the framework version are the spec's own
// (fixtures/e2e/local-invite.sql), reset each run.
//
// Hard rule (P0-A9 / GitGuardian): every id is a neutral test string.

import { ATLAS_JWT_COOKIE } from "../lib/auth";
import { expectNoSeriousAxe, seriousAxeViolations } from "./axe-gate";
import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";

const TENANT = "00000000-0000-0000-0000-000000003225";
const ADMIN = "44444444-4444-4444-4444-444444443225";
const FV = "e2e32250-0000-0000-0000-0000000f0002";
const NAME = "Whole company (local-invite-3225)";
const INVITEE = "second-person-3225-e2e@example.invalid";
const PASSWORD = "e2e invited person passphrase";

const DEAD_LINK = "this invite link is not valid";

function atlasBaseURL(): string {
  return process.env.ATLAS_HTTP_URL ?? "http://localhost:8080";
}

function webBaseURL(): string {
  return process.env.PLATFORM_BASE_URL ?? "http://localhost:3000";
}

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
      `#3225: ${method} ${path} returned ${res.status}: ${await res.text()}`,
    );
  }
  return (await res.json()) as Record<string, unknown>;
}

async function mintAdminJWT(): Promise<string> {
  const res = await platform("", "POST", "/v1/test/issue-jwt", {
    tenant_id: TENANT,
    user_id: `user:${ADMIN}`,
    roles: ["admin"],
    super_admin: false,
    web_sign_in: true,
  });
  return res.token as string;
}

test.describe("#3225 — invite a second person with a link", () => {
  // #3380 — one worker: beforeAll runs once per worker, and a second run
  // creates a second scope with this name and deletes the other's rows.
  test.describe.configure({ mode: "default" });

  let admin = "";
  test.beforeAll(async () => {
    seedFromFixture("local-invite");
    admin = await mintAdminJWT();
    const created = await platform(admin, "POST", "/v1/framework-scopes", {
      framework_version_id: FV,
      name: NAME,
      predicate: { op: "true" },
    });
    const scope = created.framework_scope as { id: string };
    await platform(admin, "PATCH", `/v1/framework-scopes/${scope.id}/submit`);
  });

  // #3262. The bundle has no mail server, so the browser's invite calls are
  // answered here: the two reissue buttons differ only in what they send.
  test("Reissue and email asks for email; Reissue does not", async ({
    page,
  }) => {
    await page.context().addCookies([
      {
        name: ATLAS_JWT_COOKIE,
        value: admin,
        url: webBaseURL(),
        httpOnly: true,
        sameSite: "Lax",
      },
    ]);
    const invite = {
      id: "55555555-5555-5555-5555-555555553262",
      email: "pending-3262-e2e@example.invalid",
      display_name: "Pending Person",
      role: "viewer",
      expires_at: "2030-01-01T00:00:00Z",
      created_at: "2026-01-01T00:00:00Z",
      expired: false,
      invited_by: "admin@example.invalid",
      unusable: "sender_not_admin",
    };
    const sent: unknown[] = [];
    await page.route("**/api/admin/users/invites", (route) =>
      route.fulfill({
        json: { items: [invite], enabled: true, email_available: true },
      }),
    );
    await page.route("**/api/admin/users/invites/*/reissue", (route) => {
      const body = route.request().postDataJSON() as { send_email: boolean };
      sent.push(body);
      return route.fulfill({
        json: { invite, token: "t.neutral", email_sent: body.send_email },
      });
    });

    await page.goto("/admin/users");
    const row = page.getByTestId(`invite-row-${invite.email}`);
    await expect(row.getByTestId("invite-unusable")).toContainText(
      "stopped being an admin",
    );
    const card = page.getByTestId("invites-card");
    await row.getByRole("button", { name: "Reissue and email" }).click();
    await expect(card.getByText("It was also emailed.")).toBeVisible();
    await row.getByRole("button", { name: "Reissue", exact: true }).click();
    await expect(card.getByText("It was also emailed.")).toBeHidden();
    await expect
      .poll(() => sent)
      .toEqual([{ send_email: true }, { send_email: false }]);
  });

  test("the invited person signs in and approves the admin's scope", async ({
    page,
    browser,
  }) => {
    await page.context().addCookies([
      {
        name: ATLAS_JWT_COOKIE,
        value: admin,
        url: webBaseURL(),
        httpOnly: true,
        sameSite: "Lax",
      },
    ]);
    await page.goto("/admin/users");
    const card = page.getByTestId("invites-card");
    await card.getByLabel("Name").fill("Second Person");
    await card.getByLabel("Email").fill(INVITEE);
    await card.getByLabel("Role").selectOption("grc_engineer");
    await card.getByRole("button", { name: "Create invite" }).click();

    const link = await card.getByTestId("invite-link").inputValue();
    expect(link).toContain("/login/invite#");
    await expect(card.getByTestId(`invite-row-${INVITEE}`)).toBeVisible();
    expectNoSeriousAxe(
      await seriousAxeViolations(page),
      "/admin/users with an issued link and a pending invite",
    );

    // The second person: a browser with no session at all.
    const invited = await browser.newContext({ baseURL: webBaseURL() });
    try {
      const theirs = await invited.newPage();
      await theirs.goto(link);
      // The token leaves the address bar as soon as the page has it.
      await expect(theirs).toHaveURL(/\/login\/invite$/);
      // A refusal keeps the link usable on the same page.
      await theirs.getByLabel("New password").fill(PASSWORD);
      await theirs.getByLabel("Confirm password").fill(`${PASSWORD} typo`);
      await theirs
        .getByRole("button", { name: "Set password and sign in" })
        .click();
      await expect(
        theirs.getByText("the passwords do not match"),
      ).toBeVisible();

      await theirs.getByLabel("New password").fill(PASSWORD);
      await theirs.getByLabel("Confirm password").fill(PASSWORD);
      expectNoSeriousAxe(await seriousAxeViolations(theirs), "/login/invite");
      await theirs
        .getByRole("button", { name: "Set password and sign in" })
        .click();
      await theirs.waitForURL("**/dashboard", { timeout: 30_000 });

      await theirs.goto(`/framework-scopes/${FV}`);
      const approve = theirs.getByTestId("framework-scope-approve");
      await expect(approve).toHaveText("Approve", { timeout: 30_000 });
      await approve.click();
      const row = theirs.getByRole("row").filter({ hasText: NAME });
      await expect(row).toContainText("approved");

      // The link worked once.
      await invited.clearCookies();
      await theirs.goto("/login");
      await theirs.goto(link);
      await theirs.getByLabel("New password").fill(PASSWORD);
      await theirs.getByLabel("Confirm password").fill(PASSWORD);
      await theirs
        .getByRole("button", { name: "Set password and sign in" })
        .click();
      await expect(theirs.getByText(DEAD_LINK)).toBeVisible();
    } finally {
      await invited.close();
    }
  });
});
