// #2081 — the grouped sidebar: groups, labels, and the gates per role,
// flag and catalog.

import { describe, expect, test } from "vitest";

import { csfVersionFromFrameworks } from "@/lib/api/self.server";
import {
  buildNav,
  NAV_GROUPS,
  type NavFacts,
  UNLISTED_ROUTES,
} from "@/lib/nav";
import { PAGE_TITLES } from "@/lib/page-titles";

type State = "on" | "switched_off";

// The `GET /v1/me/modules` body, with each module in the given state.
function modules(
  board: State,
  vendorClaims: State,
  questionnaires: State = "on",
) {
  return [
    {
      key: "questionnaires",
      name: "Questionnaires",
      state: questionnaires,
      pages: ["/questionnaires"],
    },
    {
      key: "board_reporting",
      name: "Board reporting",
      state: board,
      pages: ["/board-packs"],
    },
    {
      key: "vendor_claims",
      name: "Vendor claims",
      state: vendorClaims,
      pages: ["/oscal/component-definitions"],
    },
  ];
}

const ALL_ON = modules("on", "on");
const DEFAULTS = modules("switched_off", "switched_off");
const CSF = "11111111-1111-4111-8111-1111111c5f20";

// The bodies `/v1/me` returns for each role. Only a super-admin passes
// shouldShowAdminEntry (#2216).
const ME = {
  superAdmin: { is_admin: false, roles: ["super_admin"] },
  admin: { is_admin: false, roles: ["admin", "grc_engineer"] },
  viewer: { is_admin: false, roles: ["viewer"] },
  auditor: { is_admin: false, roles: ["auditor"] },
  unknown: {},
};

function facts(over: Partial<NavFacts>): NavFacts {
  return { me: ME.viewer, modules: DEFAULTS, csfVersionId: null, ...over };
}

function labels(f: NavFacts): string[] {
  return buildNav(f).flatMap((g) => g.items.map((i) => i.label));
}

describe("buildNav — groups", () => {
  test("lists every page in its group, in order, with everything on", () => {
    const nav = buildNav(
      facts({ me: ME.superAdmin, modules: ALL_ON, csfVersionId: CSF }),
    );
    expect(nav.map((g) => [g.label, g.items.map((i) => i.label)])).toEqual([
      [
        "Program",
        [
          "Dashboard",
          "Approvals",
          "Notifications",
          "Calendar",
          "Metrics",
          "Activity",
        ],
      ],
      [
        "Controls",
        ["Controls", "Evidence", "Exceptions", "Implementation checklist"],
      ],
      ["Risks", ["Risk register", "Risk taxonomy", "Action plans"]],
      [
        "Audit",
        [
          "Audit periods",
          "Framework scopes",
          "Board packs",
          "CSF assessment",
          "Vendor claims",
        ],
      ],
      [
        "Library",
        [
          "Policies",
          "Vendors",
          "Personnel security",
          "Questionnaires",
          "Frameworks",
          "SCF catalog",
          "Audited under",
        ],
      ],
      ["Settings & admin", ["Settings", "Admin"]],
    ]);
  });

  test("every entry's label is the title of the route it opens", () => {
    const nav = buildNav(
      facts({ me: ME.superAdmin, modules: ALL_ON, csfVersionId: CSF }),
    );
    for (const item of nav.flatMap((g) => g.items)) {
      expect(item.label).toBe(PAGE_TITLES[item.route]);
    }
  });

  test("every titled route is in exactly one group, or deliberately unlisted", () => {
    const routes = NAV_GROUPS.flatMap((g) => g.routes);
    expect(new Set(routes).size).toBe(routes.length);
    for (const route of UNLISTED_ROUTES) {
      expect(routes).not.toContain(route);
    }
    expect([...routes, ...UNLISTED_ROUTES].sort()).toEqual(
      Object.keys(PAGE_TITLES).sort(),
    );
  });

  // Slice 100 F-3 / #2774: the hierarchy opens from /risks, not the
  // sidebar, for every caller.
  test("Risk hierarchy is never listed", () => {
    expect(
      labels(facts({ me: ME.superAdmin, modules: ALL_ON, csfVersionId: CSF })),
    ).not.toContain("Risk hierarchy");
  });

  test("CSF assessment links to the loaded framework version", () => {
    const csf = buildNav(facts({ csfVersionId: CSF }))
      .flatMap((g) => g.items)
      .find((i) => i.route === "/csf");
    expect(csf?.href).toBe(`/csf/${CSF}`);
  });
});

describe("buildNav — gates", () => {
  test("flags off: Board packs and Vendor claims are not listed", () => {
    const l = labels(facts({ modules: DEFAULTS }));
    expect(l).not.toContain("Board packs");
    expect(l).not.toContain("Vendor claims");
  });

  test("each flag shows only its own entry", () => {
    const board = labels(facts({ modules: modules("on", "switched_off") }));
    expect(board).toContain("Board packs");
    expect(board).not.toContain("Vendor claims");
    const oscal = labels(facts({ modules: modules("switched_off", "on") }));
    expect(oscal).toContain("Vendor claims");
    expect(oscal).not.toContain("Board packs");
  });

  test("Questionnaires switched off: it is not listed", () => {
    const l = labels(facts({ modules: modules("on", "on", "switched_off") }));
    expect(l).not.toContain("Questionnaires");
    expect(l).toContain("Board packs");
  });

  test("modules unknown (read failed): nothing is gated in the nav", () => {
    const l = labels(facts({ modules: null }));
    expect(l).toContain("Questionnaires");
    expect(l).toContain("Board packs");
  });

  test("no CSF framework loaded: CSF assessment is not listed", () => {
    expect(labels(facts({ csfVersionId: null }))).not.toContain(
      "CSF assessment",
    );
  });

  test("Admin is listed for a super-admin only", () => {
    expect(labels(facts({ me: ME.superAdmin }))).toContain("Admin");
    expect(labels(facts({ me: ME.admin }))).not.toContain("Admin");
    expect(labels(facts({ me: ME.unknown }))).not.toContain("Admin");
  });

  // The restructure must not show a viewer or an auditor anything the
  // flat pre-#2081 nav hid: no Admin, no flag-gated entry with its flag
  // off. These are the entries such a caller saw before, under the new
  // labels, plus the three pages that were URL-only (Exceptions,
  // Implementation checklist, Framework scopes).
  for (const role of ["viewer", "auditor"] as const) {
    test(`${role}: no Admin and no gated entry with flags off`, () => {
      expect(labels(facts({ me: ME[role], modules: DEFAULTS }))).toEqual([
        "Dashboard",
        "Approvals",
        "Notifications",
        "Calendar",
        "Metrics",
        "Activity",
        "Controls",
        "Evidence",
        "Exceptions",
        "Implementation checklist",
        "Risk register",
        "Risk taxonomy",
        "Action plans",
        "Audit periods",
        "Framework scopes",
        "Policies",
        "Vendors",
        "Personnel security",
        "Questionnaires",
        "Frameworks",
        "SCF catalog",
        "Audited under",
        "Settings",
      ]);
    });

    test(`${role}: flags on add the gated entries but never Admin`, () => {
      const l = labels(
        facts({ me: ME[role], modules: ALL_ON, csfVersionId: CSF }),
      );
      expect(l).toContain("Board packs");
      expect(l).toContain("Vendor claims");
      expect(l).toContain("CSF assessment");
      expect(l).not.toContain("Admin");
    });
  }
});

describe("csfVersionFromFrameworks", () => {
  test("returns the nist_csf framework's latest version", () => {
    expect(
      csfVersionFromFrameworks({
        frameworks: [
          { slug: "scf", latest_version_id: "scf-v" },
          { slug: "nist_csf", latest_version_id: CSF },
        ],
      }),
    ).toBe(CSF);
  });

  test.each([
    ["no nist_csf framework", { frameworks: [{ slug: "iso27001" }] }],
    [
      "nist_csf with no version",
      { frameworks: [{ slug: "nist_csf", latest_version_id: "" }] },
    ],
    ["a malformed body", { frameworks: "nope" }],
    ["null", null],
  ])("returns null for %s", (_, body) => {
    expect(csfVersionFromFrameworks(body)).toBeNull();
  });
});
