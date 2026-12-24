// #3440 — approving the AI board narrative in the web app, one section at a
// time.
//
// MOCK STRATEGY: the /api/board/narrative BFFs and /api/me are mocked on the
// browser context, so no model runs. The platform's side (which sections a
// caller reads, and the reject) is covered against Postgres in
// internal/boardnarrative. The Board reporting module gate runs server-side
// against the real platform (global-setup turns it on).

import type { Page, Route } from "@playwright/test";

import { expect, test } from "./fixtures";

const PERIOD = "2026-06-30";
const CONTROL = "3f2c9a10-1b2d-4c3e-8f90-0123456789ab";

function record(section: string, over: Record<string, unknown> = {}) {
  return {
    record_id: `rec-${section}`,
    section,
    period_end: PERIOD,
    draft: `Draft for ${section} (${CONTROL}).`,
    final_text: "",
    citations: [{ kind: "control", id: CONTROL }],
    human_approved: false,
    model_name: "model",
    model_version: "1",
    model_provider: "ollama-local",
    cloud_routed: false,
    updated_at: "2026-07-01T00:00:00Z",
    content_hash: `hash-${section}`,
    ...over,
  };
}

function json(body: unknown, status = 200) {
  return {
    status,
    contentType: "application/json",
    body: JSON.stringify(body),
  };
}

async function open(
  page: Page,
  sections: ReturnType<typeof record>[],
  opts: {
    isTenantAdmin?: boolean;
    approveRefusal?: string;
    meFails?: boolean;
  } = {},
) {
  const sent: { path: string; body: unknown }[] = [];
  const context = page.context();
  await context.route("**/api/me", (route) => {
    if (opts.meFails) {
      return route.fulfill(json({ error: "platform error" }, 500));
    }
    return route.fulfill(
      json({
        user_id: "u1",
        roles: ["grc_engineer"],
        is_admin: false,
        is_approver: true,
        is_tenant_admin: opts.isTenantAdmin ?? true,
        has_tenant_role: true,
      }),
    );
  });
  await context.route("**/api/board/narrative?**", (route) =>
    route.fulfill(json({ sections })),
  );
  await context.route("**/api/board/narrative/*", (route: Route) => {
    const path = new URL(route.request().url()).pathname.split("/").pop()!;
    const body = route.request().postDataJSON();
    sent.push({ path, body });
    if (path === "approve") {
      if (opts.approveRefusal) {
        return route.fulfill(json({ error: opts.approveRefusal }, 403));
      }
      const s = sections.find((x) => x.record_id === body.record_id)!;
      if (body.content_hash !== s.content_hash) {
        return route.fulfill(json({ error: "the content changed" }, 409));
      }
      Object.assign(s, {
        content_hash: `${s.content_hash}-approved`,
        human_approved: true,
        final_text: body.final_text,
        updated_at: "2026-07-02T00:00:00Z",
      });
    }
    if (path === "reject") {
      sections.splice(
        sections.findIndex((x) => x.record_id === body.record_id),
        1,
      );
      return route.fulfill({ status: 204 });
    }
    return route.fulfill(json({ suppressed: true, reason: "banned_phrase" }));
  });
  await page.goto(`/board-packs/narrative?period_end=${PERIOD}`);
  return sent;
}

const card = (page: Page, key: string) =>
  page.getByTestId(`narrative-section-${key}`);

test("approving one section records it and leaves the others alone", async ({
  authedPage: page,
}) => {
  const sent = await open(page, [
    record("control_coverage_summary"),
    record("risk_posture_summary"),
  ]);
  const coverage = card(page, "control_coverage_summary");
  const risk = card(page, "risk_posture_summary");

  await expect(coverage.getByTestId("narrative-citations")).toContainText(
    CONTROL,
  );
  await expect(
    coverage.getByTestId("narrative-citations").getByRole("link"),
  ).toHaveAttribute("href", `/controls/${CONTROL}`);

  const text = `Edited coverage text (${CONTROL}).`;
  await coverage.getByTestId("narrative-text").fill(text);
  await coverage.getByTestId("narrative-approve").click();

  await expect(coverage.getByTestId("narrative-state")).toHaveText("Approved");
  await expect(
    coverage.getByRole("heading", { name: "Control coverage" }),
  ).toBeFocused();
  await expect(risk.getByTestId("narrative-state")).toHaveText("Not approved");
  expect(sent).toEqual([
    {
      path: "approve",
      body: {
        record_id: "rec-control_coverage_summary",
        final_text: text,
        content_hash: "hash-control_coverage_summary",
      },
    },
  ]);

  // An edit is not shown as approved.
  await coverage.getByTestId("narrative-text").fill(`${text} More.`);
  await expect(coverage.getByTestId("narrative-state")).toHaveText(
    "Not approved",
  );
  await expect(coverage.getByTestId("narrative-edited-note")).toBeVisible();
});

test("approval is not offered while a citation does not resolve", async ({
  authedPage: page,
}) => {
  await open(page, [record("control_coverage_summary")]);
  const coverage = card(page, "control_coverage_summary");
  const approve = coverage.getByTestId("narrative-approve");
  const text = coverage.getByTestId("narrative-text");
  await expect(approve).toBeEnabled();

  for (const bad of [
    "",
    "Coverage is 84%.",
    `(${CONTROL}) (99999999-1b2d-4c3e-8f90-0123456789ab)`,
  ]) {
    await text.fill(bad);
    await expect(approve).toBeDisabled();
    await expect(coverage.getByTestId("narrative-blocker")).toBeVisible();
  }
});

test("a refused approval shows the platform's message", async ({
  authedPage: page,
}) => {
  await open(page, [record("control_coverage_summary")], {
    approveRefusal: "approve this in the web app",
  });
  const coverage = card(page, "control_coverage_summary");
  await coverage.getByTestId("narrative-approve").click();
  await expect(coverage.getByTestId("narrative-failure")).toContainText(
    "approve this in the web app",
  );
  await expect(coverage.getByTestId("narrative-state")).toHaveText(
    "Not approved",
  );
});

test("reject and regenerate-over-approval both ask first", async ({
  authedPage: page,
}) => {
  const sent = await open(page, [
    record("control_coverage_summary"),
    record("risk_posture_summary", {
      human_approved: true,
      final_text: `Approved (${CONTROL}).`,
    }),
  ]);
  const coverage = card(page, "control_coverage_summary");
  const risk = card(page, "risk_posture_summary");

  await expect(risk.getByTestId("narrative-reject")).toHaveCount(0);
  await risk.getByTestId("narrative-generate").click();
  await expect(risk.getByTestId("narrative-confirm")).toContainText(
    "removes its approval",
  );
  // Cancel has focus, and cancelling or Escape hands it back.
  await expect(risk.getByTestId("narrative-confirm-cancel")).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(risk.getByTestId("narrative-confirm")).toHaveCount(0);
  await expect(risk.getByTestId("narrative-generate")).toBeFocused();
  await risk.getByTestId("narrative-generate").click();
  await risk.getByTestId("narrative-confirm-cancel").click();
  await expect(risk.getByTestId("narrative-generate")).toBeFocused();
  expect(sent).toHaveLength(0);
  await risk.getByTestId("narrative-generate").click();
  await risk.getByTestId("narrative-confirm-ok").click();
  await expect(risk.getByTestId("narrative-withheld")).toContainText(
    "stored text is unchanged",
  );
  expect(sent[0]).toEqual({
    path: "generate",
    body: { period_end: PERIOD, section: "risk_posture_summary" },
  });

  await coverage.getByTestId("narrative-reject").click();
  expect(sent).toHaveLength(1);
  await coverage.getByTestId("narrative-confirm-ok").click();
  await expect(coverage.getByTestId("narrative-state")).toHaveText("No text");
  await expect(
    coverage.getByRole("heading", { name: "Control coverage" }),
  ).toBeFocused();
  expect(sent[1]).toEqual({
    path: "reject",
    body: {
      record_id: "rec-control_coverage_summary",
      content_hash: "hash-control_coverage_summary",
    },
  });
});

test("regenerating asks before discarding edits or a newer approval", async ({
  authedPage: page,
}) => {
  const sections = [
    record("control_coverage_summary"),
    record("risk_posture_summary"),
  ];
  const sent = await open(page, sections);
  const coverage = card(page, "control_coverage_summary");
  const risk = card(page, "risk_posture_summary");

  await coverage.getByTestId("narrative-text").fill(`Mine (${CONTROL}).`);
  await coverage.getByTestId("narrative-generate").click();
  await expect(coverage.getByTestId("narrative-confirm")).toContainText(
    "unsaved edits",
  );

  // Someone else approves after this page loaded.
  Object.assign(sections[1], { human_approved: true, final_text: "Theirs." });
  await risk.getByTestId("narrative-generate").click();
  await expect(risk.getByTestId("narrative-confirm")).toContainText(
    "removes its approval",
  );
  expect(sent).toHaveLength(0);
});

test("a changed record closes an open confirmation", async ({
  authedPage: page,
}) => {
  const sections = [
    record("control_coverage_summary"),
    record("risk_posture_summary"),
  ];
  const sent = await open(page, sections);
  const coverage = card(page, "control_coverage_summary");

  await coverage.getByTestId("narrative-reject").click();
  await expect(coverage.getByTestId("narrative-confirm")).toBeVisible();

  // A newer draft arrives with the refetch another section's action causes.
  Object.assign(sections[0], {
    content_hash: "hash-newer",
    updated_at: "2026-07-03T00:00:00Z",
  });
  await card(page, "risk_posture_summary")
    .getByTestId("narrative-approve")
    .click();
  await expect(coverage.getByTestId("narrative-confirm")).toHaveCount(0);
  expect(sent.map((s) => s.path)).toEqual(["approve"]);
});

test("approving a section that has since changed shows the new text", async ({
  authedPage: page,
}) => {
  const sections = [record("control_coverage_summary")];
  const sent = await open(page, sections);
  const coverage = card(page, "control_coverage_summary");
  await expect(coverage.getByTestId("narrative-approve")).toBeEnabled();

  const newer = `Newer coverage text (${CONTROL}).`;
  Object.assign(sections[0], { draft: newer, content_hash: "hash-newer" });
  await coverage.getByTestId("narrative-approve").click();

  await expect(coverage.getByTestId("narrative-text")).toHaveValue(newer);
  await expect(coverage.getByTestId("narrative-failure")).toContainText(
    "the content changed",
  );
  await expect(coverage.getByTestId("narrative-state")).toHaveText(
    "Not approved",
  );
  expect(sent.map((s) => s.path)).toEqual(["approve"]);
});

test("a failed permission check is reported", async ({ authedPage: page }) => {
  await open(page, [record("control_coverage_summary")], { meFails: true });
  await expect(page.getByTestId("narrative-me-error")).toBeVisible();
  await expect(page.getByTestId("narrative-state")).toHaveCount(0);
});

test("a later refusal replaces an earlier one", async ({
  authedPage: page,
}) => {
  await open(page, [record("control_coverage_summary")], {
    approveRefusal: "approve this in the web app",
  });
  const coverage = card(page, "control_coverage_summary");
  await coverage.getByTestId("narrative-approve").click();
  await expect(coverage.getByTestId("narrative-failure")).toBeVisible();
  await coverage.getByTestId("narrative-generate").click();
  await expect(coverage.getByTestId("narrative-withheld")).toContainText(
    "Try generating again.",
  );
  await expect(coverage.getByTestId("narrative-failure")).toHaveCount(0);
});

test("someone who cannot approve reads the narrative without controls", async ({
  authedPage: page,
}) => {
  // What the platform returns to them: approved sections, no draft.
  await open(
    page,
    [
      record("control_coverage_summary", {
        draft: undefined,
        human_approved: true,
        final_text: "Approved coverage text.",
      }),
    ],
    { isTenantAdmin: false },
  );
  const coverage = card(page, "control_coverage_summary");
  await expect(coverage.getByTestId("narrative-final-text")).toHaveText(
    "Approved coverage text.",
  );
  await expect(page.getByTestId("narrative-text")).toHaveCount(0);
  await expect(page.getByTestId("narrative-approve")).toHaveCount(0);
  await expect(page.getByTestId("narrative-reject")).toHaveCount(0);
  await expect(page.getByTestId("narrative-generate")).toHaveCount(0);
});

test("fits a phone screen", async ({ authedPage: page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page, [record("control_coverage_summary")]);
  await expect(
    card(page, "control_coverage_summary").getByTestId("narrative-approve"),
  ).toBeVisible();
  await expect(page.getByTestId("narrative-citations")).toBeVisible();
  expect(
    await page.evaluate(
      () =>
        document.documentElement.scrollWidth -
        document.documentElement.clientWidth,
    ),
  ).toBeLessThanOrEqual(0);
});
