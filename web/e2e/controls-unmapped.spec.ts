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
const WHO = "a3215000-0000-4000-8000-000000000009";
const EDITOR = "a3215000-0000-4000-8000-000000000008";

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
    anchor_fit_note: fit === "none" ? "Nothing covered ethics lunches." : null,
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
      // #3373: the mapped control left its owner behind; the other nothing.
      links_left_behind: {
        owners: verb === "anchor" ? 1 : 0,
        risks: 0,
        exceptions: 0,
        versions:
          verb === "anchor"
            ? [
                {
                  control_id: id,
                  version: 1,
                  owners: 1,
                  risks: 0,
                  exceptions: 0,
                  carry_forward_path: `/v1/controls/${id}/carry-forward`,
                },
              ]
            : [],
      },
    });
  });
  await page.route("**/api/controls/*/coverage", (route) =>
    json(route, 200, {
      requirements: [
        { edge_id: "e3215", framework_name: "SOC 2", code: "CC6.1" },
        {
          edge_id: "e3215-2",
          framework_name: "SOC 2",
          code: "CC6.2",
          exclusion: { justification: "Not offered." },
        },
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
  // Picking writes nothing: the fit is asked, with neither preselected.
  await expect(page.getByTestId("unmapped-stays-behind")).toContainText(
    "until a tenant admin carries them forward. Its evidence and state stay there",
  );
  await expect(page.getByTestId("anchor-fit-exact")).not.toBeChecked();
  await expect(page.getByTestId("anchor-fit-partial")).not.toBeChecked();
  await expect(page.getByTestId("anchor-fit-confirm")).toBeDisabled();
  expect(captured).toEqual([]);
  // #3319: the question takes focus, and Cancel hands it back to the pick.
  await expect(page.getByTestId("anchor-fit-question")).toBeFocused();
  await page
    .getByTestId("anchor-fit-question")
    .getByRole("button", { name: "Cancel" })
    .click();
  await expect(page.getByTestId("unmapped-pick")).toBeFocused();
  await page.getByTestId("unmapped-pick").click();
  // A partial fit needs its note.
  await page.getByTestId("anchor-fit-partial").check();
  await expect(page.getByTestId("anchor-fit-confirm")).toBeDisabled();
  await page.getByTestId("anchor-fit-note").fill("Misses hardware tokens.");
  await page.getByTestId("anchor-fit-confirm").click();
  await expect(page.getByTestId("unmapped-count")).toHaveText("1 control left");
  await expect(page.getByTestId("unmapped-coverage")).toHaveText(
    "Now maps to SOC 2 CC6.1, SOC 2 CC6.2 (excluded by SoA).",
  );
  const settled = page.getByTestId("unmapped-settled");
  await expect(settled.getByTestId("control-left-behind")).toContainText(
    `carry-forward ${A}`,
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
      body: {
        scf_id: "IAC-06",
        scf_release: "2026.1",
        anchor_fit: "partial",
        anchor_fit_note: "Misses hardware tokens.",
      },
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
  await expect(linked.getByTestId("unmapped-existing-note")).toContainText(
    "Nothing covered ethics lunches.",
  );
  await expect(linked.getByTestId("unmapped-no-fit")).toHaveCount(0);
  // #3319: the note is in the question too, which takes focus.
  await linked.getByTestId("unmapped-pick").click();
  await expect(linked.getByTestId("unmapped-question-note")).toContainText(
    "Nothing covered ethics lunches.",
  );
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

test("a catalog search result maps in the suggestions' release", async ({
  authedPage: page,
}) => {
  const captured = await mock(page, true);
  const searches: string[] = [];
  await page.route("**/api/controls/remap-proposals/anchors?*", (route) => {
    searches.push(new URL(route.request().url()).search);
    return json(route, 200, {
      scf_release: "2026.1",
      anchors: [
        {
          id: "s3215-hrs",
          scf_id: "HRS-05",
          family: "HRS",
          name: "Terms of employment",
          description: "",
        },
      ],
      truncated: true,
    });
  });
  await page.goto("/controls/unmapped");
  await page.getByTestId("unmapped-open").first().click();
  await page.getByTestId("unmapped-search").fill("employment");
  await page.getByRole("button", { name: "Search", exact: true }).click();
  await expect(page.getByTestId("unmapped-search-truncated")).toBeVisible();
  await page
    .getByTestId("unmapped-search-result")
    .getByTestId("unmapped-pick")
    .click();
  await page.getByTestId("anchor-fit-exact").check();
  await page.getByTestId("anchor-fit-confirm").click();
  await expect(page.getByTestId("unmapped-settled")).toHaveCount(1);

  expect(searches).toEqual(["?release=2026.1&q=employment"]);
  expect(captured).toEqual([
    {
      path: `/api/controls/${A}/anchor`,
      body: {
        scf_id: "HRS-05",
        scf_release: "2026.1",
        anchor_fit: "exact",
      },
    },
  ]);
});

test("the History tab lists each version, who made it and when", async ({
  authedPage: page,
}) => {
  await page.route(/\/api\/people(\?.*)?$/, (route) =>
    json(route, 200, {
      users: [
        { id: WHO, display_name: "Mina Mapper", status: "active" },
        { id: EDITOR, display_name: "Eli Editor", status: "active" },
      ],
      api_keys: [],
    }),
  );
  await page.route(`**/api/controls/${NEW_A}/**`, (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path.endsWith("/coverage")) {
      return json(route, 200, {
        control: {
          id: NEW_A,
          bundle_id: "org-ac-01",
          version: 2,
          title: "ORG-AC-01 control (3215)",
          control_family: "Imported",
          implementation_type: "manual_attested",
          lifecycle_state: "active",
        },
        anchor: null,
        requirements: [],
      });
    }
    if (path.endsWith("/versions")) {
      const version = {
        anchor_fit_note: null,
        scf_id: null,
        scf_release: null,
        uploaded_by: WHO,
        uploaded_at: "2026-12-01T12:00:00Z",
        note_by: null,
        note_at: null,
      };
      return json(route, 200, {
        control_id: NEW_A,
        count: 2,
        versions: [
          {
            ...version,
            control_id: NEW_A,
            version: 2,
            current: true,
            anchor_fit: "none",
            anchor_fit_note: "A lunch is not a control.",
            note_by: EDITOR,
            note_at: "2026-12-02T12:00:00Z",
          },
          {
            ...version,
            control_id: A,
            version: 1,
            current: false,
            anchor_fit: "not_mapped_yet",
            anchor_fit_note: "Nobody has looked.",
          },
        ],
      });
    }
    return json(route, 404, { error: "not in this fixture" });
  });

  await page.goto(`/controls/${NEW_A}?tab=history`);
  const entries = page.getByTestId("version-history-entry");
  await expect(entries).toHaveCount(2);
  await expect(entries.first()).toContainText("Version 2 (current)");
  await expect(entries.first()).toContainText("A lunch is not a control.");
  await expect(entries.first()).toContainText("2026");
  await expect(entries.first().getByTestId("version-history-by")).toHaveText(
    "Mina Mapper",
  );
  await expect(
    entries.first().getByTestId("version-history-note-by"),
  ).toHaveText("Eli Editor");
  await expect(entries.nth(1)).toContainText("(note author not recorded)");
  await expect(
    entries.nth(1).getByTestId("version-history-link"),
  ).toHaveAttribute("href", `/controls/${A}`);
});
