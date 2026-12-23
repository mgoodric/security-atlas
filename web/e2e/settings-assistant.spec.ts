// #3224 — Settings > AI assistants: create a key, see it once with client
// configuration, list it and revoke it.
//
// HERMETIC: /api/me/api-keys is page.route-mocked with a stateful list. The
// server side of the flow is covered by the Go integration tests.
//
// Run locally:
//   cd web
//   npx playwright test e2e/settings-assistant.spec.ts

import { expect, test } from "./fixtures";

const KEY_ID = "key_aaaaaaaa-0000-0000-0000-000000000001";
const SECRET = "e2e-assistant-key-value";

test.describe("/settings AI assistants", () => {
  test("connect shows the key once; the list revokes it", async ({
    authedPage: page,
  }) => {
    let items: Record<string, unknown>[] = [];
    let posted: unknown;

    await page.route("**/api/me/api-keys", async (route) => {
      if (route.request().method() === "POST") {
        posted = route.request().postDataJSON();
        items = [
          {
            id: KEY_ID,
            label: "AI assistant",
            last4: "alue",
            roles: ["viewer"],
            created_at: "2026-11-01T10:00:00Z",
            expires_at: "2099-01-01T00:00:00Z",
          },
        ];
        await route.fulfill({
          status: 201,
          contentType: "application/json",
          body: JSON.stringify({
            bearer_token: SECRET,
            expires_at: "2099-01-01T00:00:00Z",
          }),
        });
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          items,
          grantable_roles: ["viewer", "grc_engineer"],
        }),
      });
    });
    await page.route("**/api/me/api-keys/*", async (route) => {
      items = [];
      await route.fulfill({ status: 204, body: "" });
    });

    await page.goto("/settings");
    await page.getByTestId("settings-assistant-connect").click();
    await expect(page.getByTestId("settings-assistant-role")).toHaveValue(
      "viewer",
    );
    await expect(page.getByTestId("settings-assistant-expiry")).toHaveValue(
      "30",
    );
    await page.getByTestId("settings-assistant-create").click();

    await expect(page.getByTestId("settings-assistant-key")).toHaveText(SECRET);
    expect(posted).toEqual({
      label: "AI assistant",
      roles: ["viewer"],
      ttl_seconds: 30 * 86400,
    });
    // No command carries the key; the Claude Desktop env block does.
    for (const id of ["save-command", "claude-code"]) {
      await expect(
        page.getByTestId(`settings-assistant-${id}`),
      ).not.toContainText(SECRET);
    }
    await expect(
      page.getByTestId("settings-assistant-claude-desktop"),
    ).toContainText(`"ATLAS_API_KEY": "${SECRET}"`);

    await page.getByTestId("settings-assistant-done").click();
    await expect(page.getByText(SECRET)).toHaveCount(0);

    const row = page.getByTestId("settings-assistant-key-row");
    await expect(row).toContainText("never");
    await page.getByTestId("settings-assistant-key-actions").click();
    await page.getByTestId("settings-assistant-key-revoke").click();
    await page.getByRole("button", { name: "Revoke now" }).click();
    await expect(row).toHaveCount(0);
  });
});
