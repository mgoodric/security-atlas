// #3229 — the proposal review page's states that a live platform is hard to
// put into on demand: the reject form, a decision someone else made first,
// a failed apply, and input that cannot be applied.
//
// MOCK STRATEGY: the /api/approvals/proposals BFFs are mocked on the browser
// context. The platform's side of each answer is covered against Postgres in
// internal/api/mcpwriteproposals, and the whole path, unmocked, in
// ai-proposals-3229.spec.ts.

import type { Page, Route } from "@playwright/test";

import { expect, test } from "./fixtures";

const ID = "00000000-0000-0000-0000-000000003229";

function json(body: unknown, status = 200) {
  return {
    status,
    contentType: "application/json",
    body: JSON.stringify(body),
  };
}

type Decision = { status: number; body: unknown; then?: string };

// One proposal; a decision answers as told and moves it to `then`.
async function mock(
  page: Page,
  answer: Decision,
  review: Record<string, unknown> = {},
) {
  let state = "ai_proposed";
  const sent: string[] = [];
  await page.context().route(`**/api/approvals/proposals/${ID}`, (route) =>
    route.fulfill(
      json({
        proposal: {
          id: ID,
          tool_name: "create_risk",
          tool_input: {},
          state,
          ai_model_name: "model",
          ai_model_version: "1",
          created_by: "key_x",
          created_at: "2026-01-01T00:00:00Z",
        },
        can_decide: true,
        review:
          state === "ai_proposed"
            ? {
                summary: 'Create the risk "x"',
                changes: [{ field: "Title", proposed: "x" }],
                version: "v1",
                ...review,
              }
            : undefined,
      }),
    ),
  );
  await page
    .context()
    .route(`**/api/approvals/proposals/${ID}/*`, (route: Route) => {
      sent.push(route.request().postData() ?? "");
      if (answer.then) state = answer.then;
      return route.fulfill(json(answer.body, answer.status));
    });
  await page.goto(`/approvals/proposals/${ID}`);
  return sent;
}

test("rejecting asks for a reason and keeps focus", async ({
  authedPage: page,
}) => {
  const sent = await mock(page, { status: 200, body: {}, then: "rejected" });
  const reason = page.getByTestId("proposal-reason");

  await page.getByTestId("proposal-reject").click();
  await expect(reason).toBeFocused();
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByTestId("proposal-reject")).toBeFocused();

  await page.getByTestId("proposal-reject").click();
  await page.getByTestId("proposal-reject-confirm").click();
  await expect(page.getByTestId("proposal-failure")).toContainText("reason");
  expect(sent).toHaveLength(0);

  await reason.fill("Not now");
  await page.getByTestId("proposal-reject-confirm").click();
  await expect(page.getByTestId("proposal-outcome")).toHaveAttribute(
    "data-state",
    "rejected",
  );
  expect(sent).toEqual(['{"reason":"Not now"}']);
});

test("a decision someone else made first is reported", async ({
  authedPage: page,
}) => {
  const sent = await mock(page, {
    status: 409,
    body: { error: "not pending", code: "already_decided" },
    then: "withdrawn",
  });
  await page.getByTestId("proposal-approve").click();
  await expect(page.getByTestId("proposal-already-decided")).toBeVisible();
  await expect(page.getByTestId("proposal-outcome")).toHaveAttribute(
    "data-state",
    "withdrawn",
  );
  await expect(page.getByTestId("proposal-approve")).toHaveCount(0);
  expect(sent).toEqual(['{"review_version":"v1"}']);
});

test("a failed apply says why and the proposal stays rejectable", async ({
  authedPage: page,
}) => {
  await mock(page, {
    status: 400,
    body: {
      error: "apply: internal chain",
      message: "A risk this proposal names no longer exists.",
      code: "risk_not_found",
    },
  });
  await page.getByTestId("proposal-approve").click();
  const failure = page.getByTestId("proposal-failure");
  await expect(failure).toContainText("no longer exists");
  await expect(failure).not.toContainText("internal chain");
  await expect(page.getByTestId("proposal-reject")).toBeVisible();
});

test("input that cannot be applied offers only rejection", async ({
  authedPage: page,
}) => {
  await mock(
    page,
    { status: 200, body: {} },
    { blocked: 'a field this tool does not take: "x"' },
  );
  await expect(page.getByTestId("proposal-blocked")).toContainText(
    "does not take",
  );
  await expect(page.getByTestId("proposal-approve")).toHaveCount(0);
  await expect(page.getByTestId("proposal-reject")).toBeVisible();
});

// #3329 — the platform refuses a sign-in it cannot tell is a web one (a
// session from before the upgrade): the page says what to do.
test("a web_sign_in_required refusal tells the person to sign in again", async ({
  authedPage: page,
}) => {
  const message =
    "Do this in the web app. If you are already in the web app, sign out and sign in again.";
  await mock(page, {
    status: 403,
    body: { error: message, message, code: "web_sign_in_required" },
  });
  await page.getByTestId("proposal-approve").click();
  await expect(page.getByTestId("proposal-failure")).toContainText(
    "sign out and sign in again",
  );
  await expect(page.getByTestId("proposal-reject")).toBeVisible();
});
