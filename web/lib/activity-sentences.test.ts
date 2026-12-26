import { describe, expect, it } from "vitest";

import { AUDIT_LOG_KINDS } from "@/lib/api/audit-log";

import {
  GENERIC,
  KIND_TEMPLATES,
  describeEvent,
  groupByDay,
  targetHref,
  verbed,
} from "./activity-sentences";

const row = (
  kind: string,
  action: string,
  target_type = kind,
  target_id = "t-1",
) => ({
  kind,
  action,
  target_type,
  target_id,
});

describe("KIND_TEMPLATES (#2093)", () => {
  it("every event kind has a template or an explicit generic mapping", () => {
    const missing = AUDIT_LOG_KINDS.filter((k) => {
      const t = (KIND_TEMPLATES as Record<string, unknown>)[k];
      return !(t === GENERIC || typeof t === "function");
    });
    expect(missing).toEqual([]);
  });

  it("maps no kind the platform does not emit", () => {
    const extra = Object.keys(KIND_TEMPLATES).filter(
      (k) => !(AUDIT_LOG_KINDS as readonly string[]).includes(k),
    );
    expect(extra).toEqual([]);
  });
});

describe("describeEvent", () => {
  it("reads a lifecycle action in the past tense", () => {
    expect(describeEvent(row("exception", "approved"))).toMatchObject({
      phrase: "approved",
      noun: "exception",
      targetId: "t-1",
      href: null,
    });
    expect(describeEvent(row("framework_scope", "submit")).phrase).toBe(
      "submitted",
    );
    expect(describeEvent(row("control_import", "approve")).phrase).toBe(
      "approved",
    );
  });

  it("reads a renamed and a removed framework (#3327)", () => {
    for (const [action, phrase] of [
      ["rename_framework", "renamed"],
      ["remove_version", "removed a version of"],
      ["remove_framework", "removed"],
    ]) {
      expect(describeEvent(row("framework_import", action))).toMatchObject({
        phrase,
        noun: "framework",
        href: null,
      });
    }
  });

  it("reads an added framework and a new version of one (#3219)", () => {
    expect(
      describeEvent(row("framework_import", "add_framework")),
    ).toMatchObject({ phrase: "added", noun: "framework" });
    expect(describeEvent(row("framework_import", "add_version"))).toMatchObject(
      { phrase: "added a new version of", noun: "framework" },
    );
  });

  it("tells a carried posture target from one set by hand (#2406)", () => {
    expect(
      describeEvent(row("posture_target", "set", "framework_version")),
    ).toMatchObject({
      phrase: "set the posture target for",
      noun: "framework version",
    });
    expect(
      describeEvent(row("posture_target", "carry_over", "framework_version")),
    ).toMatchObject({
      phrase: "carried the previous version's posture target forward to",
      noun: "framework version",
    });
  });

  it("names the member whose module access changed as a person (#2466)", () => {
    const id = "6f1c2d3e-4b5a-4c6d-8e7f-901234567890";
    const s = describeEvent(
      row("module_access", "module_access.set", "user", id),
    );
    expect(s).toMatchObject({
      phrase: "changed the module access of",
      noun: "",
      targetId: id,
      href: null,
      person: true,
    });
    expect(describeEvent(row("risk", "update")).person).toBeFalsy();
  });

  it("names the person whose roles changed (#3311)", () => {
    const actor = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d";
    const other = "6f1c2d3e-4b5a-4c6d-8e7f-901234567890";
    const cases = [
      ["user_tenant_assign", "assigned roles to"],
      ["user_tenant_revoke", "removed the roles of"],
      ["user_roles_replace", "changed the roles of"],
    ];
    for (const [action, phrase] of cases) {
      const base = row("me", action, "user", actor);
      expect(
        describeEvent({
          ...base,
          payload_json: { after: { target_user_id: other } },
        }),
      ).toMatchObject({ phrase, noun: "", targetId: other, person: true });
      const withheld = describeEvent({ ...base, payload_json: null });
      expect(withheld).toMatchObject({
        phrase: `${phrase} a user`,
        targetId: "",
      });
      expect(withheld.person).toBeFalsy();
    }
  });

  it("says a role change was for a user in another organization (#3400)", () => {
    const actor = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d";
    const other = "6f1c2d3e-4b5a-4c6d-8e7f-901234567890";
    const org = "7a2d3e4f-5c6b-4d7e-9f80-012345678901";
    const cases = [
      ["user_tenant_assign", "assigned roles to"],
      ["user_tenant_revoke", "removed the roles of"],
      ["user_roles_replace", "changed the roles of"],
    ];
    for (const [action, phrase] of cases) {
      const base = row("me", action, "user", actor);
      const after = { target_user_id: other, dest_tenant_id: org };
      const s = describeEvent({
        ...base,
        payload_json: { after: { ...after, cross_tenant: true } },
      });
      expect(s).toMatchObject({
        phrase: `${phrase} a user in another organization`,
        noun: "",
        targetId: "",
        href: null,
      });
      expect(s.person).toBeFalsy();
      expect(JSON.stringify(s)).not.toContain(other);
      expect(JSON.stringify(s)).not.toContain(org);
      expect(
        describeEvent({
          ...base,
          payload_json: { after: { ...after, cross_tenant: false } },
        }),
      ).toMatchObject({ phrase, targetId: other, person: true });
    }
  });

  it("names a vendor owner change (#2450)", () => {
    expect(
      describeEvent(row("vendor", "owner_changed", "vendor")),
    ).toMatchObject({
      phrase: "changed the owner of",
      noun: "vendor",
      href: null,
    });
  });

  it("gives the exception carry-forward row its own sentence (#3179)", () => {
    expect(
      describeEvent(row("exception", "control_carried_forward")),
    ).toMatchObject({
      phrase: "carried the control link forward on",
      noun: "exception",
    });
  });

  it("names a control carry-forward (#3179)", () => {
    expect(
      describeEvent(row("control_carry_forward", "carry_forward", "control")),
    ).toMatchObject({
      phrase: "carried the links forward from",
      noun: "control",
    });
  });

  it("keeps a dotted action's prefix as a qualifier", () => {
    const s = describeEvent(row("framework_scope", "predicate.update"));
    expect(s.phrase).toBe("updated");
    expect(s.suffix).toBe("(predicate)");
  });

  it("names risk and feature-flag changes", () => {
    expect(describeEvent(row("risk", "placement_changed")).phrase).toBe(
      "moved",
    );
    expect(describeEvent(row("risk", "acceptance_approved")).phrase).toBe(
      "approved acceptance of",
    );
    expect(describeEvent(row("risk", "reopened")).phrase).toBe("reopened");
    expect(describeEvent(row("risk", "control_linked")).phrase).toBe(
      "linked a control to",
    );
    expect(describeEvent(row("risk", "control_unlinked")).phrase).toBe(
      "unlinked a control from",
    );
    expect(describeEvent(row("risk", "created")).phrase).toBe("created");
    expect(describeEvent(row("risk", "themes_changed")).phrase).toBe(
      "changed the themes of",
    );
    expect(describeEvent(row("risk", "child_linked")).phrase).toBe(
      "linked a child risk to",
    );
    expect(describeEvent(row("risk", "child_unlinked")).phrase).toBe(
      "unlinked a child risk from",
    );
    expect(describeEvent(row("risk", "something_new")).phrase).toBe("changed");
    expect(
      describeEvent(row("feature_flag", "feature_flag.disable")).phrase,
    ).toBe("disabled");
  });

  it("names no record for an account event", () => {
    const s = describeEvent(row("me", "session.revoke", "user", "u-1"));
    expect(s.phrase).toBe("revoked one of their sessions");
    expect(s.targetId).toBe("");
  });

  it("falls back to the generic sentence for a decision and an unknown kind", () => {
    expect(describeEvent(row("decision", "read", "controls"))).toMatchObject({
      phrase: 'recorded "read" on',
      noun: "controls",
    });
    expect(
      describeEvent(row("brand_new_kind", "update", "widget")),
    ).toMatchObject({
      phrase: 'recorded "update" on',
      noun: "widget",
    });
  });

  it("does not need the payload", () => {
    const withPayload = {
      ...row("risk", "fields_changed"),
      payload_json: null,
    };
    expect(() => describeEvent(withPayload)).not.toThrow();
  });
});

describe("verbed", () => {
  it("handles past-tense and irregular actions", () => {
    expect(verbed("requested").phrase).toBe("requested");
    expect(verbed("carry_over").phrase).toBe("carried over");
    expect(verbed("archive").phrase).toBe("archived");
    expect(verbed("").phrase).toBe("changed");
  });
});

describe("targetHref", () => {
  it("links controls only", () => {
    expect(targetHref("control", "abc")).toBe("/controls/abc");
    expect(targetHref("controls", "a/b")).toBe("/controls/a%2Fb");
    expect(targetHref("risk", "abc")).toBeNull();
    expect(targetHref("exception", "abc")).toBeNull();
    expect(targetHref("control", "")).toBeNull();
  });
});

describe("groupByDay", () => {
  const now = new Date(2026, 10, 16, 12, 0, 0);
  const at = (d: number, h = 9) => new Date(2026, 10, d, h).toISOString();

  it("buckets by local day, keeping input order, with Today and Yesterday labels", () => {
    const groups = groupByDay(
      [
        { id: "a", occurred_at: at(16, 11) },
        { id: "b", occurred_at: at(16, 8) },
        { id: "c", occurred_at: at(15) },
        { id: "d", occurred_at: at(10) },
      ],
      now,
      "en-US",
    );
    expect(groups.map((g) => g.label)).toEqual([
      "Today",
      "Yesterday",
      "Tuesday, November 10, 2026",
    ]);
    expect(groups[0].rows.map((r) => r.id)).toEqual(["a", "b"]);
  });

  it("puts an unparsable timestamp in its own group", () => {
    const groups = groupByDay([{ occurred_at: "nope" }], now);
    expect(groups[0].label).toBe("Unknown date");
  });
});

describe("identity provider and group mapping rows (#3412)", () => {
  const user = "6f1c2d3e-4b5a-4c6d-8e7f-901234567890";
  const idp = "via the identity provider";
  const mapping = "via a group mapping";

  it("gives each SCIM action its own sentence about the person", () => {
    const want: Record<string, string> = {
      "user.provision": "added the account of",
      "user.replace": "replaced the account details of",
      "user.patch": "updated the account of",
      "user.deprovision": "deactivated the account of",
      "user.reprovision": "reactivated the account of",
      "user.delete": "deactivated, on a delete request, the account of",
      tenant_last_admin_deprovisioned: "left no active admin by deactivating",
      "user.deprovision_refused":
        "refused a request to deactivate the account of",
      "user.address_change_refused":
        "refused a request to change the address of the account of",
    };
    for (const [action, phrase] of Object.entries(want)) {
      expect(describeEvent(row("scim", action, "user", user))).toMatchObject({
        phrase,
        noun: "",
        targetId: user,
        person: true,
        suffix: idp,
      });
    }
    expect(new Set(Object.values(want)).size).toBe(9);
  });

  const groupPhrase = (action: string, payload_json?: unknown) =>
    describeEvent({
      ...row("group_role", action, "user", user),
      payload_json,
    }).phrase;

  it("says a mapping started granting, which holds if the role was held", () => {
    expect(
      describeEvent(row("group_role", "grant", "user", user)),
    ).toMatchObject({
      phrase: "started granting a role to",
      suffix: mapping,
      person: true,
    });
    expect(groupPhrase("grant", { role: "grc_engineer" })).toBe(
      "started granting the grc engineer role to",
    );
  });

  it("says a mapping stopped granting when the role may be kept", () => {
    expect(groupPhrase("revoke")).toBe("stopped granting a role to");
    expect(groupPhrase("revoke", { role: "auditor", detail: {} })).toBe(
      "stopped granting the auditor role to",
    );
    expect(
      groupPhrase("revoke", {
        role: "auditor",
        detail: { role_removed: false },
      }),
    ).toBe("stopped granting the auditor role to");
  });

  it("says removed only when the row says the role was lost", () => {
    expect(
      groupPhrase("revoke", {
        role: "auditor",
        detail: { role_removed: true },
      }),
    ).toBe("removed the auditor role from");
  });

  it("says the account stays disabled when an admin removed it", () => {
    const phrase = (action: string, payload_json: unknown) =>
      describeEvent({ ...row("scim", action, "user", user), payload_json })
        .phrase;
    const removed = { detail: { membership_removed: true } };
    const held =
      "updated, but left disabled as an admin had removed the membership, the account of";
    for (const action of ["user.replace", "user.patch", "user.reprovision"]) {
      expect(phrase(action, removed)).toBe(held);
    }
    // A deactivation already says the account is off.
    expect(phrase("user.deprovision", removed)).toBe(
      "deactivated the account of",
    );
    expect(phrase("user.reprovision", { detail: {} })).toBe(
      "reactivated the account of",
    );
    // A caller who gets no payload cannot be told.
    expect(phrase("user.reprovision", null)).toBe("reactivated the account of");
  });

  it("reads an unknown action as a neutral text", () => {
    expect(describeEvent(row("scim", "user.x", "user", user))).toMatchObject({
      phrase: "recorded an event for",
      suffix: idp,
    });
    expect(describeEvent(row("group_role", "x", "user", user))).toMatchObject({
      phrase: "recorded a role change for",
      suffix: mapping,
    });
  });

  it("says 'a user' when the row names none", () => {
    const s = describeEvent(row("scim", "user.delete", "user", ""));
    expect(s.phrase).toBe(
      "deactivated, on a delete request, the account of a user",
    );
    expect(s.suffix).toBe(idp);
    expect(s.person).toBeUndefined();
  });
});
