// #3219 — add the organisation's own framework from a CSV, then browse it.
//
// Runs against the real platform, in a tenant of its own
// (fixtures/e2e/framework-import-3219.sql, which also seeds the SCF anchor the
// #3220 test maps to). Each run uses its own framework
// name, so a rerun on the same database adds a new framework.

import type { Route } from "@playwright/test";

import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";
import { signInToTenant } from "./tenant-session";

const TENANT = "00000000-0000-0000-0000-3219a0000001";
const ADMIN = "44444444-4444-4444-4444-3219a0000101";

test.beforeAll(() => {
  seedFromFixture("framework-import-3219");
});

const SHEET = [
  "Requirement ID,Name,Notes",
  "A.1,Keep an asset list,Every device",
  "A.2,Review access,",
  "A.1,A repeated code,",
  ",A row without a code,",
].join("\n");

test("upload, preview, confirm and browse a framework with no mappings", async ({
  authedPage: page,
}) => {
  const name = `House rules ${Date.now()}`;
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });

  await page.goto("/catalog/frameworks");
  await page.getByRole("link", { name: "Add framework" }).click();

  await page.getByLabel("Framework name").fill(name);
  await page.getByLabel("Version").fill("2026");
  await page.getByLabel("Requirements file").setInputFiles({
    name: "house-rules.csv",
    mimeType: "text/csv",
    buffer: Buffer.from(SHEET),
  });
  await page.getByRole("button", { name: "Preview" }).click();

  await expect(page.getByTestId("framework-import-summary")).toContainText(
    "Headers read from row 1. 2 rows accepted, 2 rejected.",
  );
  await expect(page.getByTestId("framework-import-row")).toHaveCount(4);
  await expect(page.getByText("code already used on row 2")).toBeVisible();

  // A column the platform did not recognise is matched by hand.
  await page.getByLabel("Description (optional)").selectOption("Notes");
  await expect(page.getByText("Every device")).toBeVisible();

  await page
    .getByRole("button", { name: "Add 2 requirements and leave out 2 rows" })
    .click();

  await expect(page).toHaveURL(/\/catalog\/frameworks\/[0-9a-f-]{36}$/);
  const rows = page.getByTestId("framework-requirement");
  await expect(rows).toHaveCount(2);
  await expect(rows.getByText("Not mapped")).toHaveCount(2);
  await expect(page.getByText("Every device")).toBeVisible();

  await page.getByRole("link", { name: "A.1" }).click();
  await expect(
    page.getByRole("heading", { name: /A\.1 — Keep an asset list/ }),
  ).toBeVisible();

  await page.goto("/catalog/frameworks");
  await expect(page.getByText(name)).toBeVisible();
});

// #3220 — map a requirement of an uploaded framework to an SCF anchor, then
// retire the mapping.
test("map an uploaded requirement to SCF and retire the mapping", async ({
  authedPage: page,
}) => {
  // Long and non-ASCII: its slug must still list and retire.
  const name = `Exigences de sécurité ${"très ".repeat(12)}${Date.now()}`;
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });

  await page.goto("/catalog/frameworks");
  await page.getByRole("link", { name: "Add framework" }).click();
  await page.getByLabel("Framework name").fill(name);
  await page.getByLabel("Version").fill("1");
  await page.getByLabel("Requirements file").setInputFiles({
    name: "rules.csv",
    mimeType: "text/csv",
    buffer: Buffer.from("Code,Title\nA.1,Use two factors\nA.2,Other"),
  });
  await page.getByRole("button", { name: "Preview" }).click();
  await page.getByRole("button", { name: "Add 2 requirements" }).click();
  await expect(page).toHaveURL(/\/catalog\/frameworks\/[0-9a-f-]{36}$/);
  const list = page.url();

  await page.getByRole("link", { name: "A.1" }).click();
  await expect(page.getByTestId("requirement-not-mapped")).toBeVisible();
  const form = page.getByTestId("add-mapping-form");
  await form.getByLabel("SCF anchor").fill("ZZ-3220");
  await form.getByRole("button", { name: /^ZZ-3220 / }).click();
  await expect(form.getByRole("button", { name: "Change" })).toBeFocused();
  await form.getByRole("button", { name: "Change" }).click();
  await expect(form.getByLabel("SCF anchor")).toBeFocused();
  await form.getByRole("button", { name: /^ZZ-3220 / }).click();
  await form.getByLabel("Relationship").selectOption("equal");
  await form.getByLabel("Strength (0 to 1)").fill("0.75");
  await form.getByLabel("Rationale").fill("Same intent");
  await form.getByRole("button", { name: "Add mapping" }).click();

  const mapping = page.getByTestId("requirement-mapping-row");
  await expect(mapping).toContainText("ZZ-3220");
  await expect(page.getByTestId("requirement-not-mapped")).toHaveCount(0);

  await page.goto(list);
  await expect(page.getByText("1 of 2 requirements mapped")).toBeVisible();
  await page.getByText("Show only unmapped").click();
  await expect(page.getByTestId("framework-requirement")).toHaveCount(1);

  // Load the second requirement's mapping from a file, using the values the
  // card shows.
  const card = page.getByTestId("mapping-import");
  const [slug, version, release] = await card.locator("code").allInnerTexts();
  await card.getByLabel("Mappings file").setInputFiles({
    name: "mappings.csv",
    mimeType: "text/csv",
    buffer: Buffer.from(
      "framework,framework_version,requirement_code,scf_release,anchor_code,relationship_type,strength,rationale,source_ref\n" +
        `${slug},${version},A.2,${release},ZZ-3220,subset_of,0.5,From a file,e2e\n`,
    ),
  });
  await card.getByRole("button", { name: "Load mappings" }).click();
  await expect(card.getByRole("status")).toContainText("1 mappings loaded.");
  await expect(page.getByText("2 of 2 requirements mapped")).toBeVisible();

  // Nothing is unmapped now, so show the whole list again.
  await page.getByText("Show only unmapped").click();
  await page.getByRole("link", { name: "A.1" }).click();
  await mapping.getByRole("button", { name: "Retire" }).click();
  await expect(mapping.getByLabel("Reason for retiring")).toBeFocused();
  await mapping.getByRole("button", { name: "Cancel" }).click();
  await expect(mapping.getByRole("button", { name: "Retire" })).toBeFocused();
  await mapping.getByRole("button", { name: "Retire" }).click();
  await mapping.getByLabel("Reason for retiring").fill("Wrong anchor");
  await mapping.getByRole("button", { name: "Retire mapping" }).click();
  await expect(page.getByTestId("requirement-not-mapped")).toBeVisible();
  // The row is gone; focus stays on the card (#3374).
  await expect(mapping).toHaveCount(0);
  await expect(
    page.getByTestId("requirement-mapping").getByText("Map to SCF", {
      exact: true,
    }),
  ).toBeFocused();
});

// #3374 — focus after a retire: it stays on the form when the retire fails,
// moves to the next mapping's button, and falls back to the card's title when
// someone else retired the last one first.
test("a retire keeps the keyboard user's place", async ({
  authedPage: page,
}) => {
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });
  await page.goto("/catalog/frameworks/import");
  await page.getByLabel("Framework name").fill(`Focus rules ${Date.now()}`);
  await page.getByLabel("Version").fill("1");
  await page.getByLabel("Requirements file").setInputFiles({
    name: "rules.csv",
    mimeType: "text/csv",
    buffer: Buffer.from("Code,Title\nA.1,Use two factors"),
  });
  await page.getByRole("button", { name: "Preview" }).click();
  await page.getByRole("button", { name: "Add 1 requirements" }).click();

  const card = page.getByTestId("mapping-import");
  await expect(card.locator("code")).toHaveCount(3);
  const [slug, version, release] = await card.locator("code").allInnerTexts();
  const line = (anchor: string) =>
    `${slug},${version},A.1,${release},${anchor},subset_of,0.5,Focus,e2e\n`;
  await card.getByLabel("Mappings file").setInputFiles({
    name: "mappings.csv",
    mimeType: "text/csv",
    buffer: Buffer.from(
      "framework,framework_version,requirement_code,scf_release,anchor_code,relationship_type,strength,rationale,source_ref\n" +
        line("ZZ-3220") +
        line("ZZ-3374"),
    ),
  });
  await card.getByRole("button", { name: "Load mappings" }).click();
  await expect(card.getByRole("status")).toContainText("2 mappings loaded.");
  await page.getByRole("link", { name: "A.1" }).click();

  const rows = page.getByTestId("requirement-mapping-row");
  await expect(rows).toHaveCount(2);
  const first = rows.first();
  const submit = first.getByRole("button", { name: "Retire mapping" });

  // A failed retire keeps its row, and focus stays on the button, which says
  // that the request is running until it ends.
  let finish = () => {};
  const held = new Promise<void>((resolve) => (finish = resolve));
  await page.route("**/api/mapping-overlays/*/retire", async (route) => {
    await held;
    await route.fulfill({ status: 500, json: { error: "nope" } });
  });
  await first.getByRole("button", { name: "Retire" }).click();
  await first.getByLabel("Reason for retiring").fill("Wrong anchor");
  await submit.click();
  const running = first.getByRole("button", { name: "Retiring…" });
  await expect(running).toBeFocused();
  await expect(running).toHaveAttribute("aria-disabled", "true");
  finish();
  await expect(first.getByRole("alert")).toBeVisible();
  await expect(submit).toBeFocused();
  await page.unroute("**/api/mapping-overlays/*/retire");

  // With another mapping left, focus goes to its button.
  const kept = (await rows.nth(1).locator("span").first().innerText()).trim();
  await submit.click();
  await expect(rows).toHaveCount(1);
  await expect(rows).toContainText(kept);
  await expect(rows.getByRole("button", { name: "Retire" })).toBeFocused();

  // Someone else retires it while the form is open: the retire fails, the row
  // goes, and focus lands on the card.
  await rows.getByRole("button", { name: "Retire" }).click();
  await rows.getByLabel("Reason for retiring").fill("Wrong anchor");
  const listed = await page.request.get(
    `/api/mapping-overlays?framework=${slug}&requirement=A.1`,
  );
  const edges = (await listed.json()).overlay_edges as {
    id: string;
    anchor_code: string;
  }[];
  const id = edges.find((e) => e.anchor_code === kept)!.id;
  const gone = await page.request.post(`/api/mapping-overlays/${id}/retire`, {
    data: { reason: "Retired elsewhere" },
  });
  expect(gone.ok()).toBe(true);
  await rows.getByRole("button", { name: "Retire mapping" }).click();
  await expect(rows).toHaveCount(0);
  await expect(
    page.getByTestId("requirement-mapping").getByRole("alert"),
  ).toContainText(`${kept}: `);
  await expect(
    page.getByTestId("requirement-mapping").getByRole("alert"),
  ).toContainText("already retired");
  await expect(
    page.getByTestId("requirement-mapping").getByText("Map to SCF", {
      exact: true,
    }),
  ).toBeFocused();
});

// A corrected version of an uploaded framework: the preview says mappings
// can be carried over once it is added.
test("the preview of a new version offers to carry mappings over", async ({
  authedPage: page,
}) => {
  const name = `Versioned rules ${Date.now()}`;
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });
  const preview = async (version: string) => {
    await page.goto("/catalog/frameworks/import");
    await page.getByLabel("Framework name").fill(name);
    await page.getByLabel("Version").fill(version);
    await page.getByLabel("Requirements file").setInputFiles({
      name: "rules.csv",
      mimeType: "text/csv",
      buffer: Buffer.from("Code,Title\nA.1,Use two factors"),
    });
    await page.getByRole("button", { name: "Preview" }).click();
  };
  await preview("1");
  await page.getByRole("button", { name: "Add 1 requirements" }).click();
  await expect(page).toHaveURL(/\/catalog\/frameworks\/[0-9a-f-]{36}$/);

  await preview("2");
  await expect(page.getByTestId("framework-import-summary")).toContainText(
    "After adding it, you can review the mappings on earlier versions and carry them over.",
  );
});

// #3349 — the corrected version offers the earlier version's mapping and
// adds it only on confirm.
test("carries a mapping over to a corrected version", async ({
  authedPage: page,
}) => {
  const name = `Carried rules ${Date.now()}`;
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });
  const add = async (version: string) => {
    await page.goto("/catalog/frameworks/import");
    await page.getByLabel("Framework name").fill(name);
    await page.getByLabel("Version").fill(version);
    await page.getByLabel("Requirements file").setInputFiles({
      name: "rules.csv",
      mimeType: "text/csv",
      buffer: Buffer.from("Code,Title\nA.1,Use two factors"),
    });
    await page.getByRole("button", { name: "Preview" }).click();
    await page.getByRole("button", { name: "Add 1 requirements" }).click();
    await expect(page).toHaveURL(/\/catalog\/frameworks\/[0-9a-f-]{36}$/);
  };

  await add("1");
  await page.getByRole("link", { name: "A.1" }).click();
  const form = page.getByTestId("add-mapping-form");
  await form.getByLabel("SCF anchor").fill("ZZ-3220");
  await form.getByRole("button", { name: /^ZZ-3220 / }).click();
  await form.getByLabel("Relationship").selectOption("equal");
  await form.getByLabel("Strength (0 to 1)").fill("0.75");
  await form.getByLabel("Rationale").fill("Same intent");
  await form.getByRole("button", { name: "Add mapping" }).click();
  await expect(page.getByTestId("requirement-mapping-row")).toContainText(
    "ZZ-3220",
  );

  await add("2");
  const carry = page.getByTestId("carry-over");
  await expect(carry.getByTestId("carry-over-mapping")).toContainText(
    "ZZ-3220",
  );
  await expect(page.getByText("0 of 1 requirements mapped")).toBeVisible();
  await carry.getByRole("button", { name: "Carry over 1 mappings" }).click();
  await expect(page.getByTestId("carry-over-status")).toContainText(
    "1 mappings carried over.",
  );
  await expect(page.getByText("1 of 1 requirements mapped")).toBeVisible();
});

// #3349 — the list changes under the person between looking and confirming.
// The platform's answers are shaped: the refusal needs a second writer.
test("a stale carry-over says so and keeps the person's ticks", async ({
  authedPage: page,
}) => {
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });
  const mapping = (id: string) => ({
    id,
    requirement_code: id,
    scf_release: "r",
    anchor_code: "ZZ-3220",
    relationship_type: "equal",
    strength: 1,
    rationale: "why",
    source_ref: "e2e",
  });
  const plan = (codes: string[]) => ({
    carry_over: {
      from: "v1",
      from_version: "1",
      to: "v2",
      to_version: "2",
      unchanged: codes.map(mapping),
      changed: [],
      gone: [],
      already_mapped: [],
      sources: [{ id: "v1", version: "1", mappings: codes.length }],
      digest: codes.join(),
    },
  });
  let refused = false;
  await page.route("**/api/mapping-overlays/carry-over**", async (route) => {
    if (route.request().method() === "POST") {
      refused = true;
      await route.fulfill({
        status: 409,
        json: { error: "the mappings changed since you looked" },
      });
      return;
    }
    await route.fulfill({
      json: plan(refused ? ["A.1", "A.2", "A.3"] : ["A.1", "A.2"]),
    });
  });
  await page.route("**/api/frameworks/versions/*/requirements", (route) =>
    route.fulfill({
      json: {
        framework: {
          name: "Shaped",
          slug: "org-shaped",
          organisation_owned: true,
        },
        version: { id: "v2", version: "2", status: "current" },
        requirements: [],
        scf_release: null,
      },
    }),
  );
  await page.goto("/catalog/frameworks/00000000-0000-4000-8000-000000003349");

  const rows = page.getByTestId("carry-over-mapping");
  await rows.filter({ hasText: "A.2" }).getByRole("checkbox").click();
  await page.getByRole("button", { name: "Carry over 1 mappings" }).click();

  await expect(page.getByTestId("framework-version-page")).toContainText(
    "the mappings changed since you looked",
  );
  await expect(rows).toHaveCount(3);
  await expect(rows.filter({ hasText: "A.3" })).toContainText(
    "New since you looked",
  );
  for (const [code, ticked] of [
    ["A.1", true],
    ["A.2", false],
    ["A.3", false],
  ] as const) {
    await expect(
      rows.filter({ hasText: code }).getByRole("checkbox"),
    ).toBeChecked({ checked: ticked });
  }
});

// #3349 — the picker must not strand the person on a source that can't be
// read, or that has no mappings left.
test("the carry-over source can always be chosen again", async ({
  authedPage: page,
}) => {
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });
  const v1 = { id: "v1", version: "1", mappings: 1 };
  const v0 = { id: "v0", version: "0", mappings: 1 };
  const plan = (from: string, sources: (typeof v1)[]) => ({
    carry_over: {
      from,
      from_version: from === "v1" ? "1" : "0",
      to: "v2",
      to_version: "2",
      unchanged: [],
      changed: [],
      gone: [],
      already_mapped: [],
      sources,
      digest: from,
    },
  });
  let v0Reads = false;
  await page.route("**/api/mapping-overlays/carry-over**", async (route) => {
    const from = new URL(route.request().url()).searchParams.get("from");
    if (from !== "v0") {
      await route.fulfill({ json: plan("v1", [v1, v0]) });
    } else if (v0Reads) {
      // Its last mapping was retired meanwhile.
      await route.fulfill({ json: plan("v0", [v1]) });
    } else {
      v0Reads = true;
      await route.fulfill({ status: 404, json: { error: "no such version" } });
    }
  });
  await page.route("**/api/frameworks/versions/*/requirements", (route) =>
    route.fulfill({
      json: {
        framework: {
          name: "Shaped",
          slug: "org-shaped",
          organisation_owned: true,
        },
        version: { id: "v2", version: "2", status: "current" },
        requirements: [],
        scf_release: null,
      },
    }),
  );
  await page.goto("/catalog/frameworks/00000000-0000-4000-8000-000000003349");

  const picker = page.getByLabel("Carry mappings from");
  await picker.selectOption("v0");
  await expect(page.getByTestId("framework-version-page")).toContainText(
    "no such version",
  );
  await expect(picker).toHaveValue("v0");
  await picker.selectOption("v1");
  await picker.selectOption("v0");
  await expect(picker).toContainText("0 (0 mappings)");
  await expect(picker).toHaveValue("v0");
  await picker.selectOption("v1");
  await expect(picker).toHaveValue("v1");
});

// The notice and the loading messages depend on states that are slow or
// expensive to set up for real, so these two shape the platform's answers.
test("needs remapping shows on your own and bundled frameworks", async ({
  authedPage: page,
}) => {
  let own = true;
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });
  await page.route("**/api/frameworks/versions/*/requirements", (route) =>
    route.fulfill({
      json: {
        framework: {
          id: "00000000-0000-0000-0000-000000003219",
          slug: "org-rules",
          name: "Rules",
          issuer: "",
          organisation_owned: own,
        },
        version: {
          id: "00000000-0000-0000-0000-000000003220",
          version: "1",
          status: "current",
        },
        scf_release: "2026.1",
        requirements: [
          {
            id: "00000000-0000-0000-0000-000000003221",
            code: "A.1",
            title: "Use two factors",
            body: "",
            mapped: false,
            needs_remap: true,
          },
        ],
      },
    }),
  );
  const url = "/catalog/frameworks/00000000-0000-0000-0000-000000003220";
  // #3349: only your own framework asks what could be carried over.
  let carryAsked = 0;
  await page.route("**/api/mapping-overlays/carry-over**", (route) => {
    carryAsked += 1;
    return route.fulfill({ json: { carry_over: null } });
  });

  await page.goto(url);
  await expect.poll(() => carryAsked).toBeGreaterThan(0);
  await expect(page.getByTestId("framework-needs-remap")).toBeVisible();
  await expect(
    page.getByText("Needs remapping", { exact: true }),
  ).toBeVisible();

  own = false;
  carryAsked = 0;
  await page.goto(url);
  await expect(page.getByTestId("framework-requirement")).toHaveCount(1);
  await expect(page.getByTestId("framework-needs-remap")).toBeVisible();
  await expect(
    page.getByText("Needs remapping", { exact: true }),
  ).toBeVisible();
  expect(carryAsked).toBe(0);
});

test("the mapping card says when it is loading and searching", async ({
  authedPage: page,
}) => {
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });
  const hold = async (route: Route) => {
    await held;
    await route.continue();
  };
  await page.route("**/api/mapping-overlays?*", hold);
  await page.route("**/api/controls/remap-proposals/anchors?*", hold);

  await page.goto("/catalog/frameworks/import");
  await page.getByLabel("Framework name").fill(`Slow rules ${Date.now()}`);
  await page.getByLabel("Version").fill("1");
  await page.getByLabel("Requirements file").setInputFiles({
    name: "rules.csv",
    mimeType: "text/csv",
    buffer: Buffer.from("Code,Title\nA.1,Use two factors"),
  });
  await page.getByRole("button", { name: "Preview" }).click();
  await page.getByRole("button", { name: "Add 1 requirements" }).click();
  await page.getByRole("link", { name: "A.1" }).click();

  const card = page.getByTestId("requirement-mapping");
  await expect(card.getByText("Loading your mappings…")).toBeVisible();
  await card.getByLabel("SCF anchor").fill("ZZ-3220");
  await expect(card.getByText("Searching…")).toBeVisible();
  release();
  await expect(card.getByText("Loading your mappings…")).toHaveCount(0);
  await expect(card.getByText("Searching…")).toHaveCount(0);
});

// #3329 — the organisation's mappings on a bundled framework are loaded on
// the framework page and retired on the requirement page. Real platform,
// demo tenant; fixtures/e2e/bundled-mapping.sql seeds the framework.
test("a bundled framework takes a mapping file, and its mappings retire", async ({
  authedPage: page,
}) => {
  seedFromFixture("bundled-mapping");
  const versionId = "e2e33290-0000-0000-0000-0000000f0003";
  const requirementId = "e2e33290-0000-0000-0000-00000000b001";

  await page.goto(`/catalog/frameworks/${versionId}`);
  const card = page.getByTestId("mapping-import");
  await expect(card).toContainText("scf_release is");
  const list = await page.request.get(
    `/api/frameworks/versions/${versionId}/requirements`,
  );
  const release = (await list.json()).scf_release as string;
  await card.getByLabel("Mappings file").setInputFiles({
    name: "mappings.csv",
    mimeType: "text/csv",
    buffer: Buffer.from(
      "framework,framework_version,requirement_code,scf_release,anchor_code,relationship_type,strength,rationale,source_ref\n" +
        `bm-e2e,2026-bm-e2e,BM-01,${release},BM-E2E-A1,equal,1,Same ask,Auditor letter`,
    ),
  });
  await card.getByRole("button", { name: "Load mappings" }).click();
  await expect(card.getByRole("status")).toContainText("1 mappings loaded.");

  await page.goto(`/requirements/${requirementId}`);
  const mine = page.getByTestId("requirement-mapping");
  await expect(mine.getByTestId("requirement-mapping-row")).toContainText(
    "BM-E2E-A1",
  );
  await expect(mine.getByTestId("add-mapping-form")).toHaveCount(0);
  await mine.getByRole("button", { name: "Retire" }).click();
  await mine.getByLabel("Reason for retiring").fill("Wrong anchor");
  await mine.getByRole("button", { name: "Retire mapping" }).click();
  // Retiring the last one keeps the card, so focus has a place (#3374).
  await expect(mine.getByTestId("requirement-mapping-row")).toHaveCount(0);
  await expect(mine.getByText("Your mappings", { exact: true })).toBeFocused();
});

// #3329 — load and retire are for admins and GRC engineers; the list stays
// readable. Only /api/me is shaped here.
test("a viewer reads their mappings and cannot load or retire", async ({
  authedPage: page,
}) => {
  seedFromFixture("org-mapping");
  await page.route("**/api/me", (route) =>
    route.fulfill({ json: { is_approver: false, roles: [] } }),
  );
  await page.goto("/catalog/frameworks/e2e18000-0000-0000-0000-0000000f0003");
  await expect(page.getByTestId("framework-requirement")).toHaveCount(1);
  await expect(page.getByTestId("mapping-import")).toHaveCount(0);

  await page.goto("/requirements/e2e18000-0000-0000-0000-00000000b001");
  const mine = page.getByTestId("requirement-mapping");
  await expect(mine.getByTestId("requirement-mapping-row")).toContainText(
    "OM-E2E-A2",
  );
  await expect(mine.getByRole("button", { name: "Retire" })).toHaveCount(0);
});

// #3327 — "None" for the description column, and the inputs locked while a
// request is in flight.
test("description can be matched to no column, inputs locked meanwhile", async ({
  authedPage: page,
}) => {
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });
  await page.goto("/catalog/frameworks/import");
  await page.getByLabel("Framework name").fill(`No notes ${Date.now()}`);
  await page.getByLabel("Version").fill("1");
  await page.getByLabel("Requirements file").setInputFiles({
    name: "rules.csv",
    mimeType: "text/csv",
    buffer: Buffer.from("Code,Title,Description\nA.1,Use two factors,Secret"),
  });
  await page.getByRole("button", { name: "Preview" }).click();
  await expect(page.getByText("Secret")).toBeVisible();

  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  await page.route("**/api/frameworks/imports/preview", async (route) => {
    await held;
    await route.continue();
  });
  const description = page.getByLabel("Description (optional)");
  await description.selectOption({ label: "None" });
  await expect(page.getByLabel("Framework name")).toBeDisabled();
  await expect(page.getByLabel("Requirements file")).toBeDisabled();
  await expect(description).toBeDisabled();
  release();
  await expect(description).toBeEnabled();
  await expect(page.getByText("Secret")).toHaveCount(0);
});

// #3327 — rename, then remove, an uploaded framework.
test("rename and remove an uploaded framework", async ({
  authedPage: page,
}) => {
  const typo = `Huose rules ${Date.now()}`;
  const name = typo.replace("Huose", "House");
  await signInToTenant(page, {
    tenantId: TENANT,
    userId: ADMIN,
    roles: ["admin"],
  });
  await page.goto("/catalog/frameworks/import");
  await page.getByLabel("Framework name").fill(typo);
  await page.getByLabel("Version").fill("1");
  await page.getByLabel("Requirements file").setInputFiles({
    name: "rules.csv",
    mimeType: "text/csv",
    buffer: Buffer.from("Code,Title\nA.1,Use two factors"),
  });
  await page.getByRole("button", { name: "Preview" }).click();
  await page.getByRole("button", { name: "Add 1 requirements" }).click();
  await expect(page).toHaveURL(/\/catalog\/frameworks\/[0-9a-f-]{36}$/);

  await page.goto("/catalog/frameworks");
  await page.getByRole("button", { name: `Rename ${typo}` }).click();
  await page.getByLabel("New name").fill(name);
  await page.getByRole("button", { name: "Save name" }).click();
  const remove = page.getByRole("button", {
    name: `Remove ${name}`,
    exact: true,
  });
  await expect(remove).toBeVisible();

  await remove.click();
  const dialog = page.getByTestId("framework-remove-dialog");
  await expect(dialog).toContainText(`${name}, with its version 1`);
  await expect(dialog).toContainText("1 requirement");

  // #3435 — refused because the list changed, and the refreshed preview says
  // the framework is now in use: the uses are listed under the refusal.
  const preview = "**/api/frameworks/*/removal";
  const removal = "**/api/frameworks/*?confirm=*";
  await page.route(removal, (route) =>
    route.fulfill({
      status: 409,
      json: { error: "this framework changed since you looked" },
    }),
  );
  await page.route(preview, async (route) => {
    const res = await route.fetch();
    await route.fulfill({
      response: res,
      json: {
        ...(await res.json()),
        uses: [{ kind: "audit_periods", count: 1, names: ["FY26 audit"] }],
      },
    });
  });
  await dialog.getByRole("button", { name: "Remove framework" }).click();
  await expect(dialog).toContainText("changed since you looked");
  await expect(dialog.getByTestId("framework-in-use")).toContainText(
    "FY26 audit",
  );
  await expect(
    dialog.getByRole("button", { name: "Remove framework" }),
  ).toHaveCount(0);
  await page.unroute(preview);
  await page.unroute(removal);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);

  await remove.click();
  await dialog.getByRole("button", { name: "Remove framework" }).click();
  await expect(page.getByText(name)).toHaveCount(0);
});
