// #3444 — the board pack shows the approved board narrative, and says which
// section is out of date before the person tries to publish. The pack read is
// mocked; the platform behaviour is covered by the Go integration tests.

import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";

// Mirrors the id in fixtures/e2e/board-pack-detail.sql.
const PACK_ID = "21800000-0000-4000-8000-000000000218";

test.describe("board pack narrative", () => {
  test.beforeAll(() => {
    seedFromFixture("board-pack-detail");
  });

  test("approved text and the out-of-date warning are shown", async ({
    authedPage: page,
  }) => {
    await page.route(`**/api/board-packs/${PACK_ID}`, async (route) => {
      const response = await route.fetch();
      const pack = await response.json();
      pack.content.narrative = [
        {
          record_id: "r1",
          key: "control_coverage_summary",
          title: "Control coverage summary",
          text: "1. First line [1]\n2. Second line",
          sources: ["Enforce MFA"],
          source_hash: "h",
          drafted_on: "2026-03-02",
          prompt_version: "p1",
          approver: "a1",
          model_name: "llama3.1",
          model_version: "8b",
          model_provider: "ollama-local",
        },
      ];
      pack.stale_narrative = ["control_coverage_summary"];
      await route.fulfill({ response, json: pack });
    });
    await page.goto(`/board-packs/${PACK_ID}`);

    const block = page.getByTestId("board-narrative");
    await expect(block).toContainText("2. Second line", { timeout: 30_000 });
    await expect(block).toContainText(
      "AI-assisted draft (llama3.1 8b, ollama-local), approved by a person.",
    );
    await expect(block).toContainText("[1] Enforce MFA");
    await expect(block).toContainText("Text and figures drafted 2026-03-02.");
    await expect(block.getByTestId("board-narrative-stale")).toBeVisible();
    await expect(page.getByTestId("publish-submit")).toBeDisabled();
    await expect(page.getByTestId("publish-blocked")).toContainText(
      "Control coverage summary",
    );
    await expect(page.getByTestId("narrative-stale")).toContainText(
      "Control coverage summary",
    );
  });
});
