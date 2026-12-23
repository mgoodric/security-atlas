// #3302 — with the session gone, a page redirects to sign-in, an API call
// answers 401, and a download link saves nothing and says to sign in again.

import { expect, test } from "./fixtures";

const EXPORT = "/api/admin/exceptions/export?format=csv";

test("a page redirects to sign-in, an API call answers 401", async ({
  request,
}) => {
  const page = await request.get("/exceptions", { maxRedirects: 0 });
  expect(page.status()).toBe(307);
  expect(page.headers()["location"]).toContain("/login?from=%2Fexceptions");

  const api = await request.get(EXPORT, { maxRedirects: 0 });
  expect(api.status()).toBe(401);
  expect(await api.json()).toEqual({ error: "unauthenticated" });
});

for (const [name, cookie] of [
  ["gone", null],
  ["refused by the platform", "expired-session"],
] as const) {
  test(`with the session ${name}, a download saves nothing and asks to sign in`, async ({
    authedPage: page,
    baseURL,
  }) => {
    const downloads: string[] = [];
    page.on("download", (d) => downloads.push(d.suggestedFilename()));
    await page.goto("/exceptions");
    const link = page
      .locator('a[href^="/api/admin/exceptions/export"]')
      .first();
    await expect(link).toBeVisible();
    await page.waitForLoadState("networkidle");

    await page.context().clearCookies();
    if (cookie) {
      await page
        .context()
        .addCookies([{ name: "atlas_jwt", value: cookie, url: baseURL! }]);
    }
    await link.click();

    await expect(page).toHaveURL(/\/login\?from=%2Fexceptions/);
    await expect(page.locator("#signin-local-error")).toHaveText(
      "Your session has expired. Sign in again.",
    );
    expect(downloads).toEqual([]);
  });
}
