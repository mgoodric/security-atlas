// #3226 — change your own local password, and reset it from an admin's link,
// against the real platform.
//
// The tenant, its admin and an SSO-only member are the spec's own
// (fixtures/e2e/local-password.sql), reset each run. The local account is made
// here through the invite flow.
//
// Hard rule (P0-A9 / GitGuardian): every id is a neutral test string.

import { ATLAS_JWT_COOKIE } from "../lib/auth";
import { expectNoSeriousAxe, seriousAxeViolations } from "./axe-gate";
import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";

const TENANT = "00000000-0000-0000-0000-000000003226";
const ADMIN = "44444444-4444-4444-4444-444444443226";
const SSO_USER = "55555555-5555-5555-5555-555555553226";
const EMAIL = "local-person-3226-e2e@example.invalid";
const FIRST = "e2e first passphrase 3226";
const SECOND = "e2e second passphrase 3226";
const THIRD = "e2e third passphrase 3226";

const atlas = process.env.ATLAS_HTTP_URL ?? "http://localhost:8080";
const web = process.env.PLATFORM_BASE_URL ?? "http://localhost:3000";

function call(path: string, bearer: string, body?: unknown) {
  return fetch(`${atlas}${path}`, {
    method: body === undefined ? "GET" : "POST",
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
}

async function tokenFrom(res: Response): Promise<string> {
  expect(res.ok, `${res.url} returned ${res.status}`).toBe(true);
  return ((await res.json()) as { token: string }).token;
}

const login = (password: string) =>
  call("/auth/local/login", "", {
    tenant_id: TENANT,
    email: EMAIL,
    password,
  });

const session = (value: string) => ({
  name: ATLAS_JWT_COOKIE,
  value,
  url: web,
  httpOnly: true,
  sameSite: "Lax" as const,
});

// A token issued in the same second as a password change is refused with the
// ones before it.
const nextSecond = () => new Promise((r) => setTimeout(r, 1100));

test.describe("#3226 — change and reset a local password", () => {
  let admin = "";
  test.beforeAll(async () => {
    seedFromFixture("local-password");
    admin = await tokenFrom(
      await call("/v1/test/issue-jwt", "", {
        tenant_id: TENANT,
        user_id: `user:${ADMIN}`,
        roles: ["admin"],
        super_admin: false,
        // Inviting and resetting take a web sign-in.
        web_sign_in: true,
      }),
    );
  });

  test("change it in Settings, then reset it from an admin's link", async ({
    page,
    browser,
  }) => {
    const invite = await tokenFrom(
      await call("/v1/admin/users/invites", admin, {
        display_name: "Local Person",
        email: EMAIL,
        role: "viewer",
      }),
    );
    const here = await tokenFrom(
      await call("/auth/local/invite", "", { token: invite, password: FIRST }),
    );
    const elsewhere = await tokenFrom(await login(FIRST));

    // Change: in Settings, with the current password.
    await page.context().addCookies([session(here)]);
    await page.goto("/settings");
    const profile = page.getByTestId("settings-section-profile");
    const form = page.getByTestId("settings-change-password");
    await expect(form).toBeVisible();
    await expect(form).toContainText("API keys keep working");
    // Not an admin, so there is no key list here, only how to revoke.
    await expect(form).toContainText("revoke any you created through the API");
    await expect(profile).toContainText(
      "You sign in to this account with an email and password.",
    );
    await expect(profile).not.toContainText("managed by IdP");

    await form.getByLabel("Current password").fill("not the password");
    await form.getByLabel("New password", { exact: true }).fill(SECOND);
    await form.getByLabel("Confirm new password").fill(SECOND);
    await form.getByRole("button", { name: "Change password" }).click();
    await expect(form.getByRole("alert")).toContainText("current password");

    await form.getByLabel("Current password").fill(FIRST);
    await form.getByRole("button", { name: "Change password" }).click();
    await expect(form.getByRole("status")).toHaveText("Password changed.");
    expectNoSeriousAxe(await seriousAxeViolations(page), "/settings");

    // This session goes on; the other one has ended.
    await page.reload();
    await expect(form).toBeVisible();
    expect((await call("/v1/me", here)).status).toBe(200);
    expect((await call("/v1/me", elsewhere)).status).toBe(401);
    expect((await login(FIRST)).ok).toBe(false);

    // Reset: the admin copies a link from Admin › Users.
    const adminContext = await browser.newContext({ baseURL: web });
    const theirs = await browser.newContext({ baseURL: web });
    try {
      await adminContext.addCookies([session(admin)]);
      const desk = await adminContext.newPage();
      await desk.goto("/admin/users");

      // No reset for someone who signs in only through SSO.
      await desk.getByTestId(`user-actions-${SSO_USER}`).click();
      await expect(desk.getByRole("menu")).toBeVisible();
      await expect(desk.getByTestId(`reset-password-${SSO_USER}`)).toHaveCount(
        0,
      );
      await desk.keyboard.press("Escape");

      await desk
        .getByRole("button", { name: "Actions for Local Person" })
        .click();
      await desk.getByRole("menuitem", { name: "Reset password" }).click();
      const dialog = desk.getByTestId("password-reset-dialog");
      await expect(dialog).toContainText("API keys keep working");
      await expect(dialog.getByTestId("minted-keys-none")).toBeVisible();
      await dialog.getByRole("button", { name: "Create link" }).click();
      const link = await dialog.getByTestId("reset-link").inputValue();
      expect(link).toContain("/login/reset#");
      expectNoSeriousAxe(
        await seriousAxeViolations(desk),
        "/admin/users with a reset link",
      );

      const person = await theirs.newPage();
      await person.goto(link);
      await expect(person).toHaveURL(/\/login\/reset$/);
      await person.getByLabel("New password").fill(THIRD);
      await person.getByLabel("Confirm password").fill(THIRD);
      expectNoSeriousAxe(await seriousAxeViolations(person), "/login/reset");
      await person.getByRole("button", { name: "Set password" }).click();
      await expect(person.getByRole("link", { name: "Sign in" })).toBeVisible();

      // Every earlier session has ended, the one that made the change too.
      expect((await call("/v1/me", here)).status).toBe(401);
      expect((await login(SECOND)).ok).toBe(false);
      await nextSecond();
      const after = await tokenFrom(await login(THIRD));
      expect((await call("/v1/me", after)).status).toBe(200);

      // The link worked once.
      await person.goto("/login");
      await person.goto(link);
      await person.getByLabel("New password").fill(THIRD);
      await person.getByLabel("Confirm password").fill(THIRD);
      await person.getByRole("button", { name: "Set password" }).click();
      await expect(person.getByText("reset link is not valid")).toBeVisible();
    } finally {
      await adminContext.close();
      await theirs.close();
    }
  });
});
