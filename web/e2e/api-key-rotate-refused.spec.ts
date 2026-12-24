// #3384 — Rotate on calendar feed tokens, on both pages that offer it.
//
// A key that may read the calendar has Rotate disabled with the reason, and a
// refused rotate of another key shows the platform's message. The list and
// rotate calls are mocked: the refusal itself is covered server-side (#3336).

import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";

const REFUSAL =
  "a personal API key cannot be rotated; revoke it and create another";

function cred(id: string, last4: string, kinds: string[]) {
  return {
    id,
    tenant_id: "t",
    scope_predicate: "{}",
    allowed_kinds: kinds,
    last4,
    issued_at: "2026-12-01T00:00:00Z",
    is_admin: false,
    is_approver: false,
    owner_roles: [],
  };
}

async function mockCredentials(page: Page) {
  await page.route("**/api/admin/credentials", (route) =>
    route.fulfill({
      json: {
        items: [
          cred("key_cal", "cal1", ["calendar.read.v1"]),
          cred("key_one", "one1", []),
          cred("key_two", "two2", []),
        ],
      },
    }),
  );
  await page.route("**/api/admin/credentials/*/rotate", (route) =>
    route.fulfill({ status: 403, json: { error: REFUSAL } }),
  );
}

test.describe("refused key rotation (#3384)", () => {
  test("settings API tokens", async ({ authedPage: page }) => {
    await mockCredentials(page);
    await page.goto("/settings");
    const row = (last4: string) =>
      page.getByTestId("settings-token-row").filter({ hasText: last4 });

    await row("cal1").getByTestId("settings-token-actions").click();
    await expect(
      page.getByTestId("settings-token-rotate-button"),
    ).toHaveAttribute("aria-disabled", "true");
    await expect(
      page.getByTestId("settings-token-rotate-button-reason"),
    ).toContainText("cannot be rotated");
    await page.keyboard.press("Escape");

    await row("one1").getByTestId("settings-token-actions").click();
    await page.getByTestId("settings-token-rotate-button").click();
    const modal = page.getByTestId("settings-token-rotate-modal");
    await modal.getByRole("button", { name: "Rotate now" }).click();
    await expect(modal.getByTestId("settings-token-rotate-error")).toHaveText(
      REFUSAL,
    );

    // The next token's dialog starts clean.
    await modal.getByRole("button", { name: "Cancel" }).click();
    await row("two2").getByTestId("settings-token-actions").click();
    await page.getByTestId("settings-token-rotate-button").click();
    await expect(modal).toBeVisible();
    await expect(page.getByTestId("settings-token-rotate-error")).toHaveCount(
      0,
    );
  });

  test("admin API keys", async ({ authedPage: page }) => {
    await mockCredentials(page);
    await page.goto("/admin/api-keys");

    await page.getByTestId("cred-actions-key_cal").click();
    await expect(page.getByTestId("cred-rotate-key_cal")).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await expect(page.getByTestId("cred-rotate-key_cal-reason")).toContainText(
      "cannot be rotated",
    );
    await page.keyboard.press("Escape");

    await page.getByTestId("cred-actions-key_one").click();
    await page.getByTestId("cred-rotate-key_one").click();
    await expect(page.getByTestId("cred-rotate-error")).toHaveText(REFUSAL);
  });
});

// #3391: server errors and dropped connections read as plain text, the admin
// alert names its key, and a rotated-out key offers no Rotate.
test.describe("failed rotate and revoke (#3391)", () => {
  const FAILED = {
    rotate: "The server could not rotate this key. Try again.",
    revoke: "The server could not revoke this key. Try again.",
  };
  const DROPPED = {
    rotate:
      "The connection failed, so this key may or may not have been rotated. If it was rotated, the new secret was not shown: rotate the new key to get one, then revoke the key whose secret was lost.",
    revoke:
      "The connection failed, so this key may or may not have been revoked.",
  };

  // key_one's actions answer 500; key_two's connection drops; key_old is a
  // rotated-out key still in grace, with no successor listed.
  async function mockFailures(page: Page) {
    const calls = { list: 0 };
    await page.route("**/api/admin/credentials", (route) => {
      calls.list += 1;
      return route.fulfill({
        json: {
          items: [
            cred("key_one", "one1", []),
            cred("key_two", "two2", []),
            { ...cred("key_new", "new4", []), rotated_from: "key_old" },
            {
              ...cred("key_old", "old3", []),
              retires_at: "2099-01-09T00:00:00Z",
              expires_at: "2099-01-02T03:04:00Z",
            },
          ],
        },
      });
    });
    for (const action of ["rotate", "revoke"]) {
      await page.route(`**/api/admin/credentials/key_one/${action}`, (route) =>
        route.fulfill({
          status: 500,
          json: { error: "500 Internal Server Error" },
        }),
      );
      await page.route(`**/api/admin/credentials/key_two/${action}`, (route) =>
        route.abort(),
      );
    }
    return calls;
  }

  const GRACE =
    "This key was already rotated. It works until 2099-01-02 03:04 UTC.";

  test("settings API tokens", async ({ authedPage: page }) => {
    await mockFailures(page);
    await page.goto("/settings");
    const row = (last4: string) =>
      page.getByTestId("settings-token-row").filter({ hasText: last4 });
    const modal = page.getByTestId("settings-token-rotate-modal");

    for (const [last4, text] of [
      ["one1", FAILED.rotate],
      ["two2", DROPPED.rotate],
    ]) {
      await row(last4).getByTestId("settings-token-actions").click();
      await page.getByTestId("settings-token-rotate-button").click();
      await modal.getByRole("button", { name: "Rotate now" }).click();
      await expect(modal.getByTestId("settings-token-rotate-error")).toHaveText(
        text,
      );
      // Retrying helps after a server failure, not after an unknown outcome.
      await expect(
        modal.getByRole("button", { name: "Rotate now" }),
      ).toBeEnabled({ enabled: last4 === "one1" });
      await modal.getByRole("button", { name: "Cancel" }).click();
    }

    for (const [last4, text] of [
      ["one1", FAILED.revoke],
      ["two2", DROPPED.revoke],
    ]) {
      await row(last4).getByTestId("settings-token-actions").click();
      await page.getByTestId("settings-token-revoke-button").click();
      await row(last4).getByTestId("settings-token-actions-confirm-ok").click();
      await expect(page.getByTestId("settings-token-revoke-error")).toHaveText(
        text,
      );
      await expect(
        page.getByText(`Revoke failed for the token ending ${last4}`),
      ).toBeVisible();
    }

    // Starting another action clears it.
    await row("one1").getByTestId("settings-token-actions").click();
    await page.getByTestId("settings-token-rotate-button").click();
    await expect(page.getByTestId("settings-token-revoke-error")).toHaveCount(
      0,
    );
    await modal.getByRole("button", { name: "Cancel" }).click();

    await row("old3").getByTestId("settings-token-actions").click();
    await expect(
      page.getByTestId("settings-token-rotate-button"),
    ).toHaveAttribute("aria-disabled", "true");
    await expect(
      page.getByTestId("settings-token-rotate-button-reason"),
    ).toHaveText(GRACE);
  });

  test("admin API keys", async ({ authedPage: page }) => {
    const calls = await mockFailures(page);
    await page.goto("/admin/api-keys");
    const rotateError = page.getByTestId("cred-rotate-error");
    const revokeError = page.getByTestId("cred-revoke-error");
    const rotate = async (id: string) => {
      await page.getByTestId(`cred-actions-${id}`).click();
      await page.getByTestId(`cred-rotate-${id}`).click();
    };
    const revoke = async (id: string) => {
      await page.getByTestId(`cred-actions-${id}`).click();
      await page.getByTestId(`cred-revoke-${id}`).click();
      await page.getByTestId(`cred-actions-${id}-confirm-ok`).click();
    };

    await expect(page.getByTestId("cred-actions-key_one")).toBeVisible();
    const before = calls.list;
    await rotate("key_one");
    await expect(rotateError).toHaveText(FAILED.rotate);
    await expect.poll(() => calls.list).toBeGreaterThan(before);
    await expect(
      page.getByText("Rotate failed for the key ending one1"),
    ).toBeVisible();

    // Another action clears the earlier alert.
    await revoke("key_two");
    await expect(revokeError).toHaveText(DROPPED.revoke);
    await expect(
      page.getByText("Revoke failed for the key ending two2"),
    ).toBeVisible();
    await expect(rotateError).toHaveCount(0);

    await rotate("key_two");
    await expect(rotateError).toHaveText(DROPPED.rotate);
    await expect(revokeError).toHaveCount(0);

    await revoke("key_one");
    await expect(revokeError).toHaveText(FAILED.revoke);
    await expect(rotateError).toHaveCount(0);

    await expect(page.getByTestId("cred-rotated-to-key_old")).toContainText(
      "new4",
    );
    await page.getByTestId("cred-actions-key_old").click();
    await expect(page.getByTestId("cred-rotate-key_old")).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await expect(page.getByTestId("cred-rotate-key_old-reason")).toHaveText(
      GRACE,
    );
  });
});

// #3410: the message after a rotation names the earlier of the old key's own
// expiry and the end of its grace period.
test.describe("rotation message (#3410)", () => {
  const GRACE_END = "2099-01-09T00:00:00Z";
  const CASES = [
    ["expires first", "2099-01-02T03:04:00Z", "works until 2099-01-02 03:04"],
    ["expires later", "2099-03-01T00:00:00Z", "works until 2099-01-09 00:00"],
    ["no expiry", undefined, "works until 2099-01-09 00:00"],
    ["expired", "2020-01-02T03:04:00Z", "stopped working at 2020-01-02 03:04"],
  ] as const;

  async function mockRotation(page: Page, expiresAt: string | undefined) {
    await page.route("**/api/admin/credentials", (route) =>
      route.fulfill({
        json: {
          items: [{ ...cred("key_one", "one1", []), expires_at: expiresAt }],
        },
      }),
    );
    await page.route("**/api/admin/credentials/key_one/rotate", (route) =>
      route.fulfill({
        json: {
          id: "key_new",
          bearer_token: "not-a-real-token",
          last4: "new4",
          predecessor_expires_at: GRACE_END,
        },
      }),
    );
  }

  for (const [name, expiresAt, text] of CASES) {
    test(`settings API tokens: ${name}`, async ({ authedPage: page }) => {
      await mockRotation(page, expiresAt);
      await page.goto("/settings");
      await page
        .getByTestId("settings-token-row")
        .filter({ hasText: "one1" })
        .getByTestId("settings-token-actions")
        .click();
      await page.getByTestId("settings-token-rotate-button").click();
      const modal = page.getByTestId("settings-token-rotate-modal");
      await expect(modal).toContainText(
        name === "expired"
          ? "The predecessor has already expired"
          : "The predecessor keeps working",
      );
      await modal.getByRole("button", { name: "Rotate now" }).click();
      await expect(
        page.getByTestId("settings-fresh-token-rotated-meta"),
      ).toContainText(`Predecessor ${text} UTC`);
    });

    test(`admin API keys: ${name}`, async ({ authedPage: page }) => {
      await mockRotation(page, expiresAt);
      await page.goto("/admin/api-keys");
      await page.getByTestId("cred-actions-key_one").click();
      await page.getByTestId("cred-rotate-key_one").click();
      await expect(page.getByTestId("cred-rotated-note")).toContainText(
        `Predecessor ${text} UTC`,
      );
    });
  }
});
