// #3229 — an AI proposal filed through MCP is approved in the browser and
// the risk appears in the register.
//
// Nothing is mocked: the real atlas-mcp binary files the proposal over
// stdio, and the Approvals queue, the review page and the register read it
// from the platform.
//
// ATLAS_MCP_BIN names a prebuilt atlas-mcp; CI's Playwright job sets it to
// the binary the shared build job uploads. Without it the spec falls back
// to `go run ./cmd/atlas-mcp`.

import { execFileSync } from "node:child_process";
import { resolve } from "node:path";

import { expect, test } from "./fixtures";

const REPO_ROOT = resolve(__dirname, "..", "..");

// One create_risk call, as an MCP client makes it. Returns what the server
// wrote to stdout once stdin closes.
function fileThroughMCP(args: Record<string, unknown>): string {
  const requests = [
    {
      jsonrpc: "2.0",
      id: 1,
      method: "initialize",
      params: {
        protocolVersion: "2024-11-05",
        capabilities: {},
        clientInfo: { name: "e2e-3229", version: "1" },
      },
    },
    {
      jsonrpc: "2.0",
      id: 2,
      method: "tools/call",
      params: { name: "create_risk", arguments: args },
    },
  ];
  const bin = process.env.ATLAS_MCP_BIN;
  const [cmd, argv] = bin ? [bin, []] : ["go", ["run", "./cmd/atlas-mcp"]];
  return execFileSync(cmd, argv, {
    cwd: REPO_ROOT,
    input: requests.map((r) => JSON.stringify(r)).join("\n") + "\n",
    encoding: "utf8",
    env: {
      ...process.env,
      ATLAS_BASE_URL: process.env.ATLAS_HTTP_URL ?? "http://localhost:8080",
      ATLAS_BEARER_TOKEN: process.env.TEST_BEARER,
      ATLAS_MCP_AI_MODEL_NAME: "e2e-model",
      ATLAS_MCP_AI_MODEL_VERSION: "3229",
    },
  });
}

test("a proposal filed through MCP is approved and reaches the register", async ({
  authedPage: page,
}) => {
  // `go run` compiles on a cold cache.
  test.setTimeout(180_000);
  // Unique per attempt, so a retry does not match an earlier run's rows.
  // The angle brackets must reach the page as text.
  const title = `AI proposed risk <b>${Date.now()}</b>`;
  const out = fileThroughMCP({ title, category: "operational" });
  expect(out).toContain("ai_proposed");

  await page.goto("/approvals");
  const row = page
    .getByTestId("approvals-group-ai_proposal")
    .getByTestId("approvals-row")
    .filter({ hasText: title });
  await expect(row).toContainText("AI-assisted");
  await expect(row).toContainText("e2e-model 3229");
  await row.getByRole("link").click();

  await expect(page.getByTestId("proposal-provenance")).toContainText(
    "Model e2e-model, version 3229",
  );
  await expect(page.getByTestId("proposal-changes")).toContainText(title);
  await page.getByTestId("proposal-approve").click();
  await expect(page.getByTestId("proposal-outcome")).toHaveAttribute(
    "data-state",
    "applied",
  );
  await expect(page.getByTestId("proposal-approve")).toHaveCount(0);

  await page.getByTestId("proposal-result-link").click();
  await expect(page).toHaveURL(/\/risks\/[0-9a-f-]{36}$/);
  await expect(page.getByRole("heading", { level: 1 })).toContainText(title);

  await page.goto("/risks");
  await expect(
    page
      .getByTestId("list-cell-title")
      .getByTestId("risks-row-title")
      .filter({ hasText: title }),
  ).toBeVisible();

  await page.goto("/activity");
  await expect(
    page.getByText("approved an AI proposal and applied its change").first(),
  ).toBeVisible();
});
