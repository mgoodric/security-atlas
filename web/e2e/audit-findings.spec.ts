// #3385 — the Findings tab of the audit control workspace: a finding shows its
// severity and history, lowering needs a reason, and closing asks twice.
//
// MOCK STRATEGY: the BFF surface is mocked on the browser context, as in
// audit-period-detail.spec.ts. A close cannot be undone, so the shared seed is
// not touched; the rules are covered by the Go tier.
//
// Hard rule (P0-A9 / GitGuardian): every id is a neutral test string.

import { expect, test } from "./fixtures";

const PERIOD_ID = "00000000-0000-0000-0000-000000003385";
const CONTROL_ID = "00000000-0000-0000-0000-0000000033a1";
const NOTE_ID = "00000000-0000-0000-0000-0000000033f1";
const ACTOR_ID = "00000000-0000-0000-0000-0000000033e1";

function json(body: unknown, status = 200) {
  return {
    status,
    contentType: "application/json",
    body: JSON.stringify(body),
  };
}

test("rate and close a finding from the control workspace", async ({
  authedPage: page,
}) => {
  const context = page.context();
  const finding = {
    severity: "P0",
    can_record: true,
    closed_at: undefined as string | undefined,
    history: [
      {
        kind: "severity",
        severity: "P0",
        actor: ACTOR_ID,
        created_at: "2026-02-01T00:00:00.000Z",
      },
    ],
  };
  const sent: unknown[] = [];

  await context.route(
    new RegExp(`/api/audits/${PERIOD_ID}$`),
    async (route) => {
      await route.fulfill(
        json({
          audit_period: {
            id: PERIOD_ID,
            name: "SOC 2 (test-3385)",
            framework_version_id: "00000000-0000-0000-0000-0000000000ff",
            period_start: "2026-01-01T00:00:00Z",
            period_end: "2026-03-31T00:00:00Z",
            status: "open",
            created_by: "test-operator",
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-01T00:00:00Z",
          },
        }),
      );
    },
  );
  await context.route(/\/api\/controls-list$/, async (route) => {
    await route.fulfill(
      json({
        controls: [
          {
            id: CONTROL_ID,
            title: "Access reviews (test-3385)",
            control_family: "IAC",
            scf_id: "IAC-17",
            lifecycle_state: "active",
            bundle_id: "test-bundle",
          },
        ],
        count: 1,
      }),
    );
  });
  await context.route(/\/control-state\?/, async (route) => {
    await route.fulfill(
      json({
        audit_period_id: PERIOD_ID,
        control_id: CONTROL_ID,
        observations: [],
        count: 0,
      }),
    );
  });
  await context.route(/\/api\/audit\/audit-notes\/thread\?/, async (route) => {
    const url = new URL(route.request().url());
    const isFindings = url.searchParams.get("scope_type") === "finding";
    await route.fulfill(
      json({
        audit_notes: isFindings
          ? [
              {
                id: NOTE_ID,
                audit_period_id: PERIOD_ID,
                author_user_id: ACTOR_ID,
                scope_type: "finding",
                scope_id: CONTROL_ID,
                body: "Quarterly review missed (test-3385)",
                visibility: "shared",
                created_at: "2026-02-01T00:00:00.000Z",
                updated_at: "2026-02-01T00:00:00.000Z",
                finding,
              },
            ]
          : [],
      }),
    );
  });
  await context.route(/\/api\/people/, async (route) => {
    await route.fulfill(
      json({
        users: [
          {
            id: ACTOR_ID,
            display_name: "Test Auditor",
            status: "active",
          },
        ],
        api_keys: [],
      }),
    );
  });
  await context.route(/\/finding-events$/, async (route, req) => {
    const event = req.postDataJSON() as { kind: string };
    sent.push(event);
    if (event.kind === "closed") finding.closed_at = "2026-02-05T00:00:00.000Z";
    await route.fulfill(json({ finding }, 201));
  });

  await page.goto(`/audits/${PERIOD_ID}`);
  await page
    .locator(
      `[data-testid="audit-period-control-row"][data-control-id="${CONTROL_ID}"]`,
    )
    .getByTestId("audit-period-control-open")
    .click();
  await page.getByTestId("tab-findings").click();

  const item = page.getByTestId("finding-item");
  await expect(item.getByTestId("finding-severity")).toHaveText("P0");
  await expect(item.getByTestId("finding-status")).toHaveText("Open");
  await expect(item.getByTestId("finding-history")).toContainText(
    "Rated P0 by Test Auditor",
  );

  // Lowering waits for a reason; closing does too.
  await item.getByTestId("finding-severity-select").selectOption("P2");
  await expect(item.getByTestId("finding-rate")).toBeDisabled();
  await expect(item.getByTestId("finding-close")).toBeDisabled();
  await item.getByTestId("finding-reason").fill("review completed");

  // The first click only asks; the second sends.
  await item.getByTestId("finding-close").click();
  await expect(item.getByTestId("finding-close")).toContainText("no reopen");
  expect(sent).toHaveLength(0);
  await item.getByTestId("finding-close").click();
  await expect(item.getByTestId("finding-status")).toHaveText("Closed");
  expect(sent).toEqual([{ kind: "closed", reason: "review completed" }]);
  // Closed with a severity: nothing left to set.
  await expect(item.getByTestId("finding-severity-select")).toHaveCount(0);
});
