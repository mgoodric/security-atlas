// #3215 — the controls not mapped yet page.
//
// Pick a suggested anchor for one control, confirm nothing fits for
// another, open a confirmed control by link, and see no choices as a
// read-only caller.
//
// HERMETIC (slice 594): every BFF the page touches is route-mocked to the
// production wire shape. The platform's list, suggestions, choices and
// refusals are pinned by internal/api/controlimports/
// unmapped_integration_test.go.

import type { Page, Route } from "@playwright/test";

import { expect, test } from "./fixtures";

const A = "a3215000-0000-4000-8000-000000000001";
const B = "a3215000-0000-4000-8000-000000000002";
const NEW_A = "a3215000-0000-4000-8000-000000000003";

function json(route: Route, status: number, body: unknown) {
  return route.fulfill({
    status,
    contentType: "application/json",
    body: JSON.stringify(body),
  });
}

function control(id: string, orgID: string, fit: string) {
  return {
    id,
    bundle_id: orgID.toLowerCase(),
    version: 1,
    title: `${orgID} control (3215)`,
    org_control_id: orgID,
    anchor_fit: fit,
    tested_under: [
      { framework: "soc2", code: "CC6.1", requirement_id: "q3215" },
    ],
  };
}

async function mock(page: Page, approver: boolean) {
  const captured: { path: string; body: unknown }[] = [];
  let list = [
    control(A, "ORG-AC-01", "not_mapped_yet"),
    control(B, "ORG-HR-01", "not_mapped_yet"),
  ];
  await page.route("**/api/me", (route) =>
    json(route, 200, { is_approver: approver, roles: [] }),
  );
  await page.route("**/api/controls/unmapped", (route) =>
    json(route, 200, { controls: list, count: list.length }),
  );
  await page.route("**/api/controls/*/anchor-suggestions", (route) => {
    const id = new URL(route.request().url()).pathname.split("/")[3];
    return json(route, 200, {
      control:
        list.find((c) => c.id === id) ?? control(id, "ORG-OLD-01", "none"),
      scf_release: "2026.1",
      candidates: [
        {
          rank: 1,
          scf_anchor_id: "s3215",
          scf_id: "IAC-06",
          title: "Multi-factor authentication",
          source: "crosswalk",
          reaches: [{ code: "CC6.1", requirement_id: "q3215" }],
          tested_count: 1,
          ai_assisted: false,
        },
      ],
    });
  });
  await page.route(/\/api\/controls\/[^/]+\/(anchor|no-fit)$/, (route) => {
    const path = new URL(route.request().url()).pathname;
    const [, , , id, verb] = path.split("/");
    captured.push({ path, body: route.request().postDataJSON() });
    list = list.filter((c) => c.id !== id);
    return json(route, 200, {
      control_id: verb === "anchor" ? NEW_A : B,
      superseded_id: id,
      version: 2,
      anchor_fit: verb === "anchor" ? "exact" : "none",
      ...(verb === "anchor" ? { scf_id: "IAC-06", scf_release: "2026.1" } : {}),
    });
  });
  await page.route("**/api/controls/*/coverage", (route) =>
    json(route, 200, {
      requirements: [
        { edge_id: "e3215", framework_name: "SOC 2", code: "CC6.1" },
      ],
    }),
  );
  return captured;
}

test("pick an anchor, then confirm nothing fits", async ({
  authedPage: page,
}) => {
  const captured = await mock(page, true);
  await page.goto("/controls/unmapped");
  await expect(page.getByTestId("unmapped-count")).toHaveText(
    "2 controls left",
  );
  const rows = page.getByTestId("unmapped-control");
  await expect(rows.first()).toContainText("ORG-AC-01");
  await expect(rows.first()).toContainText("soc2:CC6.1");

  await rows.first().getByTestId("unmapped-open").click();
  await expect(page.getByTestId("unmapped-candidate-fit")).toHaveText(
    "reaches 1 of 1: CC6.1",
  );
  await page.getByTestId("unmapped-pick").click();
  await expect(page.getByTestId("unmapped-count")).toHaveText("1 control left");
  await expect(page.getByTestId("unmapped-coverage")).toHaveText(
    "Now covers SOC 2 CC6.1.",
  );

  await rows.first().getByTestId("unmapped-open").click();
  await expect(page.getByTestId("unmapped-no-fit")).toBeDisabled();
  await page.getByTestId("unmapped-note").fill("A lunch is not a control.");
  await page.getByTestId("unmapped-no-fit").click();
  await expect(page.getByTestId("unmapped-count")).toHaveText(
    "0 controls left",
  );
  await expect(page.getByTestId("unmapped-settled")).toHaveCount(2);

  expect(captured).toEqual([
    {
      path: `/api/controls/${A}/anchor`,
      body: { scf_id: "IAC-06", scf_release: "2026.1" },
    },
    {
      path: `/api/controls/${B}/no-fit`,
      body: { note: "A lunch is not a control." },
    },
  ]);
});

test("a link opens a control confirmed as having no fit", async ({
  authedPage: page,
}) => {
  await mock(page, true);
  await page.goto(`/controls/unmapped?control=${NEW_A}`);
  const linked = page.getByTestId("unmapped-linked");
  await expect(linked).toContainText("ORG-OLD-01");
  await expect(linked.getByTestId("unmapped-pick")).toBeVisible();
  await expect(linked.getByTestId("unmapped-no-fit")).toHaveCount(0);
});

test("a caller who may not change controls gets no choices", async ({
  authedPage: page,
}) => {
  await mock(page, false);
  await page.goto("/controls/unmapped");
  await expect(page.getByTestId("unmapped-read-only")).toBeVisible();
  await page.getByTestId("unmapped-open").first().click();
  await expect(page.getByTestId("unmapped-candidate")).toBeVisible();
  await expect(page.getByTestId("unmapped-pick")).toHaveCount(0);
  await expect(page.getByTestId("unmapped-no-fit")).toHaveCount(0);
});
