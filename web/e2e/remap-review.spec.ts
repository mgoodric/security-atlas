// Issue #1778 — SCF remap review page (/controls/remap).
//
// These specs shape the page's BFF routes with page.route, using a
// release A -> release B fixture held in memory so decisions change what
// the next read returns:
//
//   * the tabs count the proposals a reviewer can still decide, per class;
//     bulk-approve sends ONE call to the bulk endpoint, naming the open
//     unchanged proposals shown (#3437), and empties the unchanged tab;
//   * resolving a split (pick a successor) and a reused_id (both meanings
//     shown, never approved by default, anchor picked by search) sends the
//     chosen anchor and takes the proposal off the page;
//   * a non-super-admin (the edge read answers 403) sees no edge
//     proposals; a super-admin sees them beside the proposal.
//
// The Postgres-backed path (RLS, the approve re-anchoring the control as a
// superseding revision, the edge read's super-admin gate) is covered by
// the Go integration tests for #1776 and #1777, and the BFF's credential
// forwarding by the vitest route tests.

import type { Page, Request } from "@playwright/test";

// The platform's response types are generated from docs/openapi.yaml
// (#2394); every mocked body below `satisfies` one, so a contract change
// fails typecheck here instead of leaving this spec green on a stale shape.
import type {
  EdgeRemapBulkResult,
  EdgeRemapProposal,
  EdgeRemapProposalsResponse,
  OverlayRemapProposal,
  RemapBulkResult,
  RemapDecision,
  RemapProposal,
  RemapProposalsResponse,
  SCFAnchor,
} from "../lib/api/remap";

import { expect, test } from "./fixtures";

const A = "test-2026.1";
const B = "test-2026.2";

function proposal(
  n: number,
  over: Partial<RemapProposal> & Pick<RemapProposal, "class">,
): RemapProposal {
  const id = `00000000-0000-4000-8000-00000000${String(1700 + n).padStart(
    4,
    "0",
  )}`;
  return {
    id,
    control_id: `00000000-0000-4000-8000-00000001${String(1700 + n).padStart(
      4,
      "0",
    )}`,
    bundle_id: `tenant-bundle-${n}`,
    title: `Control ${n}`,
    legacy_scf_id: "GOV-01",
    legacy_release: A,
    target_release: B,
    status: "open",
    successor_scf_ids: [],
    created_at: "2026-11-15T12:00:00Z",
    ...over,
  };
}

function seedProposals(): RemapProposal[] {
  return [
    proposal(1, {
      class: "unchanged",
      legacy_scf_id: "GOV-01",
      successor_scf_ids: ["GOV-01"],
    }),
    proposal(2, {
      class: "unchanged",
      legacy_scf_id: "GOV-02",
      successor_scf_ids: ["GOV-02"],
    }),
    proposal(3, {
      class: "renamed",
      legacy_scf_id: "AST-01",
      successor_scf_ids: ["AST-01"],
    }),
    proposal(4, {
      class: "split",
      title: "Privileged access is managed",
      legacy_scf_id: "IAC-21",
      successor_scf_ids: ["IAC-21.1", "IAC-21.2"],
    }),
    proposal(5, {
      class: "reused_id",
      title: "Authenticators are managed",
      legacy_scf_id: "IAC-10",
      successor_scf_ids: ["IAC-14"],
    }),
    proposal(6, { class: "no_successor", legacy_scf_id: "OPS-09" }),
    // Settled: not counted in any tab.
    proposal(7, {
      class: "unchanged",
      status: "rebound",
      successor_scf_ids: ["GOV-03"],
    }),
    proposal(8, {
      class: "split",
      status: "kept_legacy",
      successor_scf_ids: ["X-1", "X-2"],
    }),
  ];
}

const anchor = (
  scf_id: string,
  name: string,
  extra: Partial<SCFAnchor> = {},
): SCFAnchor => ({
  id: `anchor-${scf_id}`,
  scf_id,
  family: scf_id.split("-")[0] ?? "",
  name,
  description: `${name} (our wording).`,
  ...extra,
});

const CATALOG: Record<string, Record<string, SCFAnchor>> = {
  [A]: {
    "IAC-21": anchor("IAC-21", "Privileged Account Management"),
    "IAC-10": anchor("IAC-10", "Authenticator Management"),
  },
  [B]: {
    "IAC-21.1": anchor("IAC-21.1", "Privileged Account Inventory"),
    "IAC-21.2": anchor("IAC-21.2", "Privileged Session Monitoring"),
    // The reused code: in B, IAC-10 carries another control's lineage.
    "IAC-10": anchor("IAC-10", "Password-Based Authentication", {
      legacy_scf_id: "IAC-22",
    }),
    "IAC-14": anchor("IAC-14", "Authenticator Lifecycle"),
  },
};

const EDGES: EdgeRemapProposal[] = [
  {
    id: "edge-1",
    edge_id: "edge-row-1",
    framework_slug: "soc2",
    framework_version: "2017",
    requirement_id: "requirement-cc6-1",
    requirement_code: "CC6.1",
    relationship_type: "subset_of",
    strength: 1,
    mapping_tier: "canonical",
    legacy_anchor_id: "anchor-IAC-21",
    legacy_scf_id: "IAC-21",
    legacy_anchor_title: "Privileged Account Management",
    legacy_release: A,
    target_release: B,
    class: "split",
    status: "open",
    successor_scf_ids: ["IAC-21.1", "IAC-21.2"],
    created_at: "2026-11-15T12:00:00Z",
    content_digest: "digest-edge-1",
  },
];

// decided is the part of a RemapDecision every decision carries.
const decided = (p: RemapProposal, decision: string): RemapDecision => ({
  proposal_id: p.id,
  decision,
  bulk: false,
  bundle_id: p.bundle_id,
  legacy_control_id: p.control_id,
  legacy_anchor_id: `anchor-${p.legacy_scf_id}`,
  legacy_scf_id: p.legacy_scf_id,
  legacy_release: p.legacy_release,
  decided_by: "reviewer",
  decided_at: "2026-11-15T12:30:00Z",
});

type Fixture = {
  proposals: RemapProposal[];
  bulkCalls: number;
  bulkBodies: unknown[];
  approvals: { id: string; body: Record<string, unknown> }[];
};

async function mockRemap(
  page: Page,
  opts: { superAdmin: boolean },
): Promise<Fixture> {
  const fx: Fixture = {
    proposals: seedProposals(),
    bulkCalls: 0,
    bulkBodies: [],
    approvals: [],
  };

  await page.route("**/api/mapping-overlays/remap-proposals**", (route) =>
    route.fulfill({ json: { proposals: [] } }),
  );
  await page.route("**/api/admin/crosswalk-edge-remap-proposals*", (route) =>
    opts.superAdmin
      ? route.fulfill({
          status: 200,
          json: { proposals: EDGES } satisfies EdgeRemapProposalsResponse,
        })
      : route.fulfill({ status: 403, json: { error: "super_admin required" } }),
  );

  await page.route("**/api/controls/remap-proposals**", async (route) => {
    const req: Request = route.request();
    const url = new URL(req.url());
    const path = url.pathname;

    if (path.endsWith("/remap-proposals/anchors")) {
      const release = url.searchParams.get("release") ?? "";
      const cat = CATALOG[release] ?? {};
      const codes = url.searchParams.get("codes");
      if (codes !== null) {
        const anchors = Object.fromEntries(
          codes.split(",").map((c) => [c, cat[c] ?? null]),
        );
        return route.fulfill({ json: { scf_release: release, anchors } });
      }
      const q = (url.searchParams.get("q") ?? "").toLowerCase();
      const hits = Object.values(cat).filter(
        (a) =>
          a.scf_id.toLowerCase().includes(q) ||
          a.name.toLowerCase().includes(q),
      );
      return route.fulfill({
        json: { scf_release: release, anchors: hits, truncated: false },
      });
    }

    if (path.endsWith("/remap-proposals/approve-unchanged")) {
      fx.bulkCalls++;
      fx.bulkBodies.push(req.postDataJSON());
      const ids = (req.postDataJSON() as { proposal_ids: string[] })
        .proposal_ids;
      const approved = fx.proposals.filter(
        (p) =>
          ids.includes(p.id) && p.class === "unchanged" && p.status === "open",
      );
      for (const p of approved) p.status = "approved";
      return route.fulfill({
        json: {
          approved_count: approved.length,
          approved: approved.map((p) => ({
            ...decided(p, "approved"),
            bulk: true,
            new_scf_id: p.successor_scf_ids[0],
            new_release: B,
            links_left_behind: leftBehind(p.control_id),
          })),
          skipped: [],
        } satisfies RemapBulkResult,
      });
    }

    const decision = path.match(
      /remap-proposals\/([^/]+)\/(approve|reject|keep-legacy)$/,
    );
    if (decision) {
      const [, id, action] = decision;
      const p = fx.proposals.find((x) => x.id === id);
      if (!p)
        return route.fulfill({
          status: 404,
          json: { error: "remap proposal not found" },
        });
      const body = (req.postDataJSON() ?? {}) as Record<string, unknown>;
      if (action === "approve") {
        fx.approvals.push({ id: p.id, body });
        p.status = "approved";
      } else {
        p.status = action === "reject" ? "rejected" : "kept_legacy";
      }
      return route.fulfill({
        json: {
          ...decided(p, p.status),
          ...(action === "approve"
            ? {
                new_scf_id: String(body.scf_id ?? ""),
                new_release: B,
                links_left_behind: leftBehind(p.control_id),
              }
            : {}),
        } satisfies RemapDecision,
      });
    }

    return route.fulfill({
      json: {
        proposals: fx.proposals,
        count: fx.proposals.length,
        total: fx.proposals.length,
      } satisfies RemapProposalsResponse,
    });
  });

  return fx;
}

// #3373: an owner left on the replaced version.
const leftBehind = (controlID: string) => ({
  owners: 1,
  risks: 0,
  exceptions: 0,
  versions: [
    {
      control_id: controlID,
      version: 1,
      owners: 1,
      risks: 0,
      exceptions: 0,
      carry_forward_path: `/v1/controls/${controlID}/carry-forward`,
    },
  ],
});

const count = (page: Page, c: string) =>
  page.getByTestId(`remap-tab-count-${c}`);

test.describe("SCF remap review", () => {
  test("counts per class; bulk-approve unchanged empties that tab in one call", async ({
    authedPage: page,
  }) => {
    const fx = await mockRemap(page, { superAdmin: false });
    await page.goto("/controls/remap");

    await expect(page.getByTestId("remap-review-page")).toBeVisible();
    await expect(count(page, "unchanged")).toHaveText("2");
    await expect(count(page, "renamed")).toHaveText("1");
    await expect(count(page, "split")).toHaveText("1");
    await expect(count(page, "reused_id")).toHaveText("1");
    await expect(count(page, "no_successor")).toHaveText("1");

    await expect(page.getByTestId("remap-proposal")).toHaveCount(2);
    await page.getByTestId("remap-bulk-approve").click();

    await expect(count(page, "unchanged")).toHaveText("0");
    await expect(page.getByTestId("remap-tab-empty")).toBeVisible();
    await expect(page.getByTestId("remap-proposal")).toHaveCount(0);
    expect(fx.bulkCalls).toBe(1);
    // The two open unchanged proposals shown, and nothing else.
    expect(fx.bulkBodies).toEqual([
      {
        proposal_ids: [
          "00000000-0000-4000-8000-000000001701",
          "00000000-0000-4000-8000-000000001702",
        ],
      },
    ]);
    await expect(page.getByTestId("remap-bulk-result")).toHaveText(
      "2 approved.",
    );
    expect(fx.approvals).toHaveLength(0);
    // Each approved control says what stayed behind.
    await expect(page.getByTestId("remap-left-behind")).toHaveCount(2);
    await expect(page.getByTestId("remap-left-behind").first()).toContainText(
      "1 owner link",
    );
    // The other tabs are untouched.
    await expect(count(page, "split")).toHaveText("1");
  });

  test("resolving a split and a reused_id re-anchors those controls", async ({
    authedPage: page,
  }) => {
    const fx = await mockRemap(page, { superAdmin: false });
    await page.goto("/controls/remap");

    // Split: the legacy anchor beside both successors; approve needs a pick.
    await page.getByTestId("remap-tab-split").click();
    const split = page.getByTestId("remap-proposal");
    await expect(split).toHaveCount(1);
    await expect(split.getByTestId("remap-legacy-anchor-title")).toHaveText(
      "Privileged Account Management",
    );
    await expect(split.getByTestId("remap-successor-title")).toHaveText([
      "Privileged Account Inventory",
      "Privileged Session Monitoring",
    ]);
    await expect(split.getByTestId("remap-approve")).toBeDisabled();
    await split.getByRole("radio", { name: "Choose IAC-21.2" }).check();
    await split.getByTestId("remap-approve").click();
    await expect(count(page, "split")).toHaveText("0");
    await expect(page.getByTestId("remap-left-behind")).toContainText(
      "controls carry-forward",
    );

    // Reused ID: flagged, both meanings shown, never approved by default.
    await page.getByTestId("remap-tab-reused_id").click();
    const reused = page.getByTestId("remap-proposal");
    await expect(reused.getByTestId("remap-reused-flag")).toBeVisible();
    await expect(reused.getByTestId("remap-reused-old")).toHaveText(
      "Authenticator Management",
    );
    await expect(reused.getByTestId("remap-reused-new")).toHaveText(
      "Password-Based Authentication",
    );
    await expect(reused.getByTestId("remap-reused-meanings")).toContainText(
      "continues IAC-22",
    );
    await expect(reused.getByTestId("remap-approve")).toBeDisabled();

    // Pick any anchor in release B through the search.
    await reused.getByTestId("remap-anchor-search").fill("lifecycle");
    await reused.getByRole("button", { name: "Search" }).click();
    await reused
      .getByTestId("remap-anchor-result")
      .filter({ hasText: "IAC-14" })
      .click();
    await expect(reused.getByTestId("remap-chosen")).toContainText("IAC-14");
    await reused.getByTestId("remap-approve").click();
    await expect(count(page, "reused_id")).toHaveText("0");

    expect(fx.approvals).toEqual([
      {
        id: "00000000-0000-4000-8000-000000001704",
        body: { scf_id: "IAC-21.2" },
      },
      {
        id: "00000000-0000-4000-8000-000000001705",
        body: { scf_id: "IAC-14" },
      },
    ]);
  });

  test("a non-super-admin sees no edge proposals", async ({
    authedPage: page,
  }) => {
    await mockRemap(page, { superAdmin: false });
    const edges = page.waitForResponse((r) =>
      r.url().includes("/api/admin/crosswalk-edge-remap-proposals"),
    );
    await page.goto("/controls/remap");
    expect((await edges).status()).toBe(403);
    await page.getByTestId("remap-tab-split").click();
    await expect(page.getByTestId("remap-proposal")).toHaveCount(1);
    await expect(page.getByTestId("remap-edges")).toHaveCount(0);
    await expect(page.getByTestId("remap-edge")).toHaveCount(0);
    await expect(page.getByTestId("remap-edges-error")).toHaveCount(0);
  });

  test("a super-admin sees the edge proposals on the anchor", async ({
    authedPage: page,
  }) => {
    await mockRemap(page, { superAdmin: true });
    await page.goto("/controls/remap");
    await page.getByTestId("remap-tab-split").click();
    const edge = page.getByTestId("remap-edge");
    await expect(edge).toHaveCount(1);
    await expect(edge).toContainText("soc2:2017 CC6.1");
  });
});

// #3329 — approving the organisation's own mappings and the crosswalk edges.
const OWN_MAPPING: OverlayRemapProposal = {
  id: "00000000-0000-4000-8000-000000003329",
  framework: "soc2",
  framework_version: "2017",
  requirement_code: "CC1.1",
  relationship_type: "equal",
  legacy_scf_id: "GOV-01",
  legacy_release: A,
  target_release: B,
  class: "unchanged",
  status: "open",
  successor_scf_ids: ["GOV-01"],
};

// meIs shapes the one /api/me field the approve buttons read.
const meIs = (page: Page, approver: boolean) =>
  page.route("**/api/me", (route) =>
    route.fulfill({ json: { is_approver: approver, roles: [] } }),
  );

test.describe("mapping remap approvals", () => {
  test("a split edge needs a chosen anchor; an own mapping approves", async ({
    authedPage: page,
  }) => {
    await mockRemap(page, { superAdmin: true });
    const sent: { path: string; body: unknown }[] = [];
    let overlayOpen = true;
    await page.route("**/api/mapping-overlays/remap-proposals**", (route) => {
      const req = route.request();
      if (req.method() === "POST") {
        sent.push({
          path: new URL(req.url()).pathname,
          body: req.postDataJSON(),
        });
        overlayOpen = false;
        return route.fulfill({ json: {} });
      }
      return route.fulfill({
        json: { proposals: overlayOpen ? [OWN_MAPPING] : [] } satisfies {
          proposals: OverlayRemapProposal[];
        },
      });
    });
    // The first approval is refused, the second goes through.
    let edgeTries = 0;
    let edgeOpen = true;
    await page.route("**/api/admin/crosswalk-edge-remap-proposals", (route) =>
      route.fulfill({
        json: {
          proposals: edgeOpen
            ? [
                ...EDGES,
                {
                  ...EDGES[0],
                  id: "edge-2",
                  requirement_code: "CC7.1",
                  legacy_scf_id: "OPS-09",
                  legacy_anchor_title: "Retired operations anchor",
                  class: "no_successor",
                  successor_scf_ids: [],
                },
              ]
            : [],
        } satisfies EdgeRemapProposalsResponse,
      }),
    );
    await page.route(
      "**/api/admin/crosswalk-edge-remap-proposals/*/approve",
      (route) => {
        sent.push({
          path: new URL(route.request().url()).pathname,
          body: route.request().postDataJSON(),
        });
        if (edgeTries++ === 0) {
          return route.fulfill({
            status: 409,
            json: { error: "the edge changed since this proposal" },
          });
        }
        edgeOpen = false;
        return route.fulfill({ json: {} });
      },
    );
    await page.goto("/controls/remap");

    const overlay = page.getByTestId("overlay-remaps");
    await overlay.getByTestId("mapping-remap-approve").click();
    await expect(page.getByTestId("overlay-remaps")).toHaveCount(0);

    const edges = page.getByTestId("edge-remaps");
    await expect(edges.getByTestId("mapping-remap")).toHaveCount(2);
    await expect(edges).toContainText("Retired operations anchor");
    const split = edges
      .getByTestId("mapping-remap")
      .filter({ hasText: "CC6.1" });
    const approve = split.getByTestId("mapping-remap-approve");
    await expect(approve).toBeDisabled();
    // Searched, as on the control cards, or one of the successors.
    await split.getByTestId("remap-anchor-search").fill("IAC-21.2");
    await split.getByRole("button", { name: "Search" }).click();
    await split.getByTestId("remap-anchor-result").click();
    await expect(split.getByTestId("remap-chosen")).toContainText("IAC-21.2");
    await expect(
      split.getByRole("radio", { name: /Privileged Session Monitoring/ }),
    ).toBeChecked();
    await approve.click();
    await expect(split.getByRole("alert")).toContainText("the edge changed");
    await approve.click();
    await expect(page.getByTestId("edge-remaps")).toHaveCount(0);

    expect(sent).toEqual([
      {
        path: "/api/mapping-overlays/remap-proposals/00000000-0000-4000-8000-000000003329/approve",
        body: {},
      },
      {
        path: "/api/admin/crosswalk-edge-remap-proposals/edge-1/approve",
        body: { scf_id: "IAC-21.2", content_digest: "digest-edge-1" },
      },
      {
        path: "/api/admin/crosswalk-edge-remap-proposals/edge-1/approve",
        body: { scf_id: "IAC-21.2", content_digest: "digest-edge-1" },
      },
    ]);
  });

  const unchangedEdge: EdgeRemapProposal = {
    ...EDGES[0]!,
    class: "unchanged",
    successor_scf_ids: ["IAC-21"],
  };
  const edgeList = (page: Page, proposals: () => EdgeRemapProposal[]) =>
    page.route("**/api/admin/crosswalk-edge-remap-proposals", (route) =>
      route.fulfill({
        json: {
          proposals: proposals(),
        } satisfies EdgeRemapProposalsResponse,
      }),
    );

  test("approve all unchanged edges sends the edges shown when it asked", async ({
    authedPage: page,
  }) => {
    await mockRemap(page, { superAdmin: false });
    let calls = 0;
    const bodies: unknown[] = [];
    let list: EdgeRemapProposal[] = [unchangedEdge];
    await edgeList(page, () => (calls === 0 ? list : []));
    await page.route(
      "**/api/admin/crosswalk-edge-remap-proposals/approve-unchanged",
      (route) => {
        calls++;
        bodies.push(route.request().postDataJSON());
        return route.fulfill({
          json: {
            approved_count: 0,
            approved: [],
            skipped: [{ proposal_id: "edge-1", reason: "the edge changed" }],
          } satisfies EdgeRemapBulkResult,
        });
      },
    );
    await page.clock.install();
    await page.goto("/controls/remap");
    await page.getByTestId("edge-remap-bulk-approve").click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toContainText("Approve 1 unchanged crosswalk edge?");
    await expect(dialog).toContainText("applies to every organisation");
    await dialog.getByRole("button", { name: "Cancel" }).click();
    expect(calls).toBe(0);

    await page.getByTestId("edge-remap-bulk-approve").click();
    // Another edge appears while the dialog is open.
    list = [
      unchangedEdge,
      { ...unchangedEdge, id: "edge-2", requirement_code: "CC6.2" },
    ];
    const refetched = page.waitForResponse((r) =>
      r.url().endsWith("/api/admin/crosswalk-edge-remap-proposals"),
    );
    // Past the query's stale time, so coming back to the tab reads again.
    await page.clock.fastForward("02:00");
    await page.evaluate(() => {
      window.dispatchEvent(new Event("visibilitychange"));
    });
    await refetched;
    await expect(
      page.getByTestId("edge-remaps").getByTestId("mapping-remap"),
    ).toHaveCount(2);
    await expect(dialog).toContainText("Approve 1 unchanged crosswalk edge?");
    await page.getByTestId("edge-remap-bulk-confirm").click();
    await expect(page.getByTestId("edge-remap-bulk-result")).toHaveText(
      "0 approved.",
    );
    // Named from what was on screen, though it has left the list.
    await expect(page.getByTestId("edge-remap-bulk-skipped")).toContainText(
      "1 skipped: soc2 CC6.1 (the edge changed)",
    );
    expect(calls).toBe(1);
    expect(bodies).toEqual([
      {
        proposals: [{ proposal_id: "edge-1", content_digest: "digest-edge-1" }],
      },
    ]);
  });

  test("a refused bulk approval and a failed own-mapping read say so", async ({
    authedPage: page,
  }) => {
    await mockRemap(page, { superAdmin: false });
    await edgeList(page, () => [unchangedEdge]);
    await page.route("**/api/mapping-overlays/remap-proposals", (route) =>
      route.fulfill({ status: 400, json: { error: "bad filter" } }),
    );
    await page.route(
      "**/api/admin/crosswalk-edge-remap-proposals/approve-unchanged",
      (route) =>
        route.fulfill({ status: 409, json: { error: "already running" } }),
    );
    await page.goto("/controls/remap");
    await expect(page.getByTestId("overlay-remaps-error")).toContainText(
      "bad filter",
    );
    await page.getByTestId("edge-remap-bulk-approve").click();
    await page.getByTestId("edge-remap-bulk-confirm").click();
    await expect(
      page.getByTestId("edge-remaps").getByRole("alert"),
    ).toContainText("already running");
  });

  test("a reused ID shows both meanings, and a failed lookup holds Approve", async ({
    authedPage: page,
  }) => {
    await mockRemap(page, { superAdmin: false });
    const reused: EdgeRemapProposal = {
      ...EDGES[0]!,
      legacy_scf_id: "IAC-10",
      legacy_anchor_title: "Authenticator Management",
      class: "reused_id",
      successor_scf_ids: ["IAC-14"],
    };
    await edgeList(page, () => [reused]);
    await page.goto("/controls/remap");
    const row = page.getByTestId("edge-remaps").getByTestId("mapping-remap");
    await expect(row.getByTestId("mapping-remap-reused")).toContainText(
      "it means Password-Based Authentication",
    );
    const approve = row.getByTestId("mapping-remap-approve");
    await expect(approve).toBeDisabled();
    await row.getByRole("radio", { name: /Authenticator Lifecycle/ }).check();
    await expect(approve).toBeEnabled();

    await page.route("**/api/controls/remap-proposals/anchors?*", (route) =>
      route.fulfill({ status: 400, json: { error: "no such release" } }),
    );
    await page.reload();
    await expect(row.getByRole("alert")).toContainText("no such release");
    await row.getByRole("radio").check();
    await expect(approve).toBeDisabled();
  });

  test("a viewer reads the proposals and gets no approve buttons", async ({
    authedPage: page,
  }) => {
    await mockRemap(page, { superAdmin: false });
    await meIs(page, false);
    await page.route("**/api/mapping-overlays/remap-proposals", (route) =>
      route.fulfill({ json: { proposals: [OWN_MAPPING] } }),
    );
    await page.goto("/controls/remap");
    const own = page.getByTestId("overlay-remaps");
    await expect(own.getByTestId("mapping-remap")).toContainText("CC1.1");
    await expect(own.getByTestId("mapping-remap-approve")).toHaveCount(0);
    // The control cards and their bulk button, the same.
    await expect(page.getByTestId("remap-tab-unchanged")).toBeVisible();
    await expect(page.getByTestId("remap-proposal").first()).toBeVisible();
    for (const id of [
      "remap-bulk-approve",
      "remap-approve",
      "remap-reject",
      "remap-keep-legacy",
    ]) {
      await expect(page.getByTestId(id)).toHaveCount(0);
    }
  });
});

// #3437: one bulk approval takes 500. What it skips is left out of the next
// call, so rows that are always skipped cannot hold back the rest.
test.describe("bulk approval above the limit", () => {
  const nth = (prefix: string, n: number) =>
    `${prefix}-${String(n).padStart(4, "0")}`;

  test("edges: the first 500 are sent, and a skipped one is left out next", async ({
    authedPage: page,
  }) => {
    await mockRemap(page, { superAdmin: false });
    let list: EdgeRemapProposal[] = Array.from({ length: 502 }, (_, i) => ({
      ...EDGES[0]!,
      id: nth("edge", i),
      requirement_code: nth("REQ", i),
      class: "unchanged",
      successor_scf_ids: ["IAC-21"],
      content_digest: nth("digest", i),
    }));
    await page.route("**/api/admin/crosswalk-edge-remap-proposals", (route) =>
      route.fulfill({
        json: { proposals: list } satisfies EdgeRemapProposalsResponse,
      }),
    );
    const sent: { proposal_id: string; content_digest: string }[][] = [];
    await page.route(
      "**/api/admin/crosswalk-edge-remap-proposals/approve-unchanged",
      (route) => {
        const { proposals } = route.request().postDataJSON() as {
          proposals: { proposal_id: string; content_digest: string }[];
        };
        sent.push(proposals);
        // The first row is always skipped; the rest are approved.
        const done = new Set(proposals.slice(1).map((p) => p.proposal_id));
        list = list.filter((e) => !done.has(e.id));
        return route.fulfill({
          json: {
            approved_count: done.size,
            approved: [],
            skipped: [{ proposal_id: "edge-0000", reason: "already mapped" }],
          } satisfies EdgeRemapBulkResult,
        });
      },
    );
    await page.goto("/controls/remap");
    const button = page.getByTestId("edge-remap-bulk-approve");
    await expect(button).toHaveText("Approve first 500 of 502 unchanged edges");
    await button.click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toContainText(
      "Approve 500 unchanged crosswalk edges?",
    );
    await expect(dialog).toContainText(
      "One approval takes 500, so 2 stay open for another.",
    );
    await page.getByTestId("edge-remap-bulk-confirm").click();

    await expect(page.getByTestId("edge-remap-bulk-left-out")).toContainText(
      "1 skipped earlier is left out of the next batch",
    );
    await expect(button).toHaveText("Approve 2 of 3 unchanged edges");
    await button.click();
    await page.getByTestId("edge-remap-bulk-confirm").click();
    await expect.poll(() => sent.length).toBe(2);

    expect(sent[0]).toHaveLength(500);
    expect(sent[0]![0]).toEqual({
      proposal_id: "edge-0000",
      content_digest: "digest-0000",
    });
    expect(sent[0]![499]!.proposal_id).toBe("edge-0499");
    expect(sent[1]!.map((p) => p.proposal_id)).toEqual([
      "edge-0500",
      "edge-0501",
    ]);
  });

  test("controls: the first 500 are sent, and a skipped one is left out next", async ({
    authedPage: page,
  }) => {
    const fx = await mockRemap(page, { superAdmin: false });
    fx.proposals = Array.from({ length: 502 }, (_, i) => ({
      ...seedProposals()[0]!,
      id: nth("proposal", i),
      control_id: nth("control", i),
      bundle_id: nth("bundle", i),
    }));
    const sent: string[][] = [];
    await page.route(
      "**/api/controls/remap-proposals/approve-unchanged",
      (route) => {
        const { proposal_ids } = route.request().postDataJSON() as {
          proposal_ids: string[];
        };
        sent.push(proposal_ids);
        const done = new Set(proposal_ids.slice(1));
        for (const p of fx.proposals) if (done.has(p.id)) p.status = "approved";
        return route.fulfill({
          json: {
            approved_count: done.size,
            approved: [],
            skipped: [
              {
                proposal_id: "proposal-0000",
                bundle_id: "bundle-0000",
                reason: "control changed",
              },
            ],
          } satisfies RemapBulkResult,
        });
      },
    );
    await page.goto("/controls/remap");
    const button = page.getByTestId("remap-bulk-approve");
    await expect(button).toHaveText("Approve first 500 of 502 unchanged");
    await button.click();
    await expect(page.getByTestId("remap-bulk-left-out")).toContainText(
      "1 skipped earlier is left out of the next batch",
    );
    await expect(button).toHaveText("Approve 2 of 3 unchanged");
    await button.click();
    await expect.poll(() => sent.length).toBe(2);

    expect(sent[0]).toHaveLength(500);
    expect(sent[1]).toEqual(["proposal-0500", "proposal-0501"]);
  });
});
