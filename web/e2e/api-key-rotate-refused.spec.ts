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
