// #3284 — the notifications page pages by the server's cursor, and Load more
// waits for a refetch. The list and mark-read calls are mocked: what is under
// test is what the page asks for; the Go integration tests cover the answers.

import { expect, test } from "./fixtures";

// PAGE mirrors NOTIFICATIONS_PAGE_SIZE: a full page, as the server sends it.
const PAGE = 50;

function row(n: number, read: boolean) {
  return {
    id: `00000000-0000-0000-0000-${String(n).padStart(12, "0")}`,
    type: "backup.failure",
    payload: {},
    created_at: "2026-05-01T12:00:00Z",
    read_at: read ? "2026-05-02T12:00:00Z" : null,
  };
}

test.describe("notification paging (#3284)", () => {
  test("Load more sends the cursor and waits for a refetch", async ({
    authedPage: page,
  }) => {
    const cursors: (string | null)[] = [];
    let marked = false;
    let release = () => {};
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });

    await page.route("**/api/audit/notifications?*", async (route) => {
      const cursor = new URL(route.request().url()).searchParams.get("cursor");
      cursors.push(cursor);
      if (cursor === "after-first-page") {
        await route.fulfill({
          json: { notifications: [row(PAGE, false)], unread_count: 1 },
        });
        return;
      }
      // The refetch that follows Mark read is held open.
      if (marked) await held;
      await route.fulfill({
        json: {
          notifications: Array.from({ length: PAGE }, (_, i) =>
            row(i, marked && i === 0),
          ),
          unread_count: PAGE,
          next_cursor: "after-first-page",
        },
      });
    });
    await page.route("**/api/notifications/*/read", async (route) => {
      marked = true;
      await route.fulfill({ json: {} });
    });

    await page.goto("/notifications");
    const rows = page.getByTestId("notification-row");
    const more = page.getByTestId("notifications-load-more");
    await expect(rows).toHaveCount(PAGE, { timeout: 30_000 });
    await expect(more).toBeEnabled();

    await rows.first().getByTestId("notification-mark-read").click();
    await expect(more).toBeDisabled();
    release();
    await expect(more).toBeEnabled();

    await more.click();
    await expect(rows).toHaveCount(PAGE + 1);
    await expect(more).toHaveCount(0);
    expect(cursors).toEqual([null, null, "after-first-page"]);
  });
});
