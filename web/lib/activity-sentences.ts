// #2093 — Activity rows as sentences.
//
// One unified-log row reads as "<Person> <phrase> <target>", built from
// an event-kind -> template map. A template sees only the row's envelope
// (kind, action, target_type, target_id). payload_json is null for rows
// whose source the caller cannot read (#2379) and carries only
// changed-field names for risk rows (#2367), so a template that reads it (a
// role change, #3311; a group-mapped role, #3412) has a sentence for its
// absence. The actor is
// rendered by <Person> on the page, not here.
//
// Every known kind is either given a template or mapped explicitly to
// GENERIC. A kind the platform adds later (the wire type is a loose
// string) falls back to the generic sentence at runtime, and
// activity-sentences.test.ts fails until it is mapped one way or the
// other.

import { AUDIT_LOG_KINDS, type AuditLogKind } from "@/lib/api/audit-log";

export type SentenceRow = {
  kind: string;
  action: string;
  target_type: string;
  target_id: string;
  // Read only for a role change, to name the person (#3311).
  payload_json?: unknown;
};

// A sentence, minus its subject. `noun` names the target's type and
// `href` is set only when the target route is one every role can open.
export type Sentence = {
  phrase: string;
  noun: string;
  targetId: string;
  href: string | null;
  // Trailing qualifier, e.g. the evidence intake outcome.
  suffix: string;
  // The target is a person: the page renders targetId with <Person>,
  // not as a short id (#2466).
  person?: boolean;
};

type Template = (row: SentenceRow) => Sentence;

export const GENERIC = "generic" as const;

// humanizeAction turns an action code into words: "feature_flag.enable"
// -> "enable", "placement_changed" -> "placement changed".
export function humanizeAction(action: string): string {
  const last = action.includes(".")
    ? action.slice(action.lastIndexOf(".") + 1)
    : action;
  return last.replace(/[_-]+/g, " ").trim().toLowerCase();
}

// Controls are the only record type every role (viewer, control_owner,
// auditor, grc_engineer, admin) is admitted to read
// (internal/authz/rego_bundle/*.rego). Any other target renders as plain text.
export function targetHref(
  targetType: string,
  targetId: string,
): string | null {
  if (!targetId) return null;
  if (targetType === "control" || targetType === "controls") {
    return `/controls/${encodeURIComponent(targetId)}`;
  }
  return null;
}

function sentence(
  row: SentenceRow,
  phrase: string,
  noun: string,
  suffix = "",
): Sentence {
  return {
    phrase,
    noun,
    targetId: row.target_id,
    href: targetHref(row.target_type, row.target_id),
    suffix,
  };
}

function nounOf(targetType: string): string {
  return targetType.replace(/[_-]+/g, " ").trim();
}

// genericSentence is the sentence for a kind without its own template:
// "<Person> recorded <action> on <target type> <id>".
export function genericSentence(row: SentenceRow): Sentence {
  const action = humanizeAction(row.action);
  return sentence(
    row,
    action ? `recorded "${action}" on` : "recorded an event on",
    nounOf(row.target_type) || "record",
  );
}

const FRAMEWORK_PHRASES: Record<string, string> = {
  add_framework: "added",
  add_version: "added a new version of",
  rename_framework: "renamed",
  remove_version: "removed a version of",
  remove_framework: "removed",
};

// Past tenses the suffix rule below would get wrong.
const PAST: Record<string, string> = {
  submit: "submitted",
  set_default: "set as default",
  carry_over: "carried over",
  duplicate: "marked as duplicate",
  delete: "deleted",
};

// verbed turns an action into a past-tense phrase: "approve" ->
// "approved", "requested" stays. A dotted action keeps its prefix as a
// qualifier: "predicate.update" -> "updated" with "(predicate)".
export function verbed(action: string): { phrase: string; qualifier: string } {
  const dot = action.lastIndexOf(".");
  const verb = dot >= 0 ? action.slice(dot + 1) : action;
  const prefix = dot >= 0 ? action.slice(0, dot).replace(/[._-]+/g, " ") : "";
  let phrase = PAST[verb];
  if (!phrase) {
    const a = verb.replace(/[_-]+/g, " ").trim().toLowerCase();
    if (!a) phrase = "changed";
    else if (/ed$/.test(a)) phrase = a;
    else phrase = a.endsWith("e") ? `${a}d` : `${a}ed`;
  }
  return { phrase, qualifier: prefix ? `(${prefix})` : "" };
}

function lifecycle(noun: string | ((row: SentenceRow) => string)): Template {
  return (row) => {
    const v = verbed(row.action);
    return sentence(
      row,
      v.phrase,
      typeof noun === "string" ? noun : noun(row),
      v.qualifier,
    );
  };
}

const ME_PHRASES: Record<string, string> = {
  "profile.update": "updated their profile",
  "preferences.update": "updated their preferences",
  "session.revoke": "revoked one of their sessions",
  mcp_proposal_withdraw: "withdrew one of their AI proposals",
  mcp_proposal_approve: "approved an AI proposal and applied its change",
  mcp_proposal_reject: "rejected an AI proposal",
};

// risk_audit_log.action_type (CHECK in migrations/sql). An action added
// there later reads "changed risk …" until it gets a phrase here.
const RISK_PHRASES: Record<string, string> = {
  placement_changed: "moved",
  category_changed: "recategorized",
  fields_changed: "edited",
  treatment_changed: "changed the treatment of",
  acceptance_proposed: "proposed acceptance of",
  acceptance_approved: "approved acceptance of",
  acceptance_rejected: "rejected acceptance of",
  acceptance_revoked: "revoked acceptance of",
  closed: "closed",
  reopened: "reopened",
  deleted: "deleted",
  control_linked: "linked a control to",
  control_unlinked: "unlinked a control from",
  created: "created",
  themes_changed: "changed the themes of",
  child_linked: "linked a child risk to",
  child_unlinked: "unlinked a child risk from",
};

// A change to another person's roles. The row's own target is the actor, so
// the person comes from the payload, which the server sends only to a caller
// allowed to see it (#3311).
const ROLE_PHRASES: Record<string, string> = {
  user_tenant_assign: "assigned roles to",
  user_tenant_revoke: "removed the roles of",
  user_roles_replace: "changed the roles of",
};

function roleChangeAfter(payload: unknown) {
  return (
    payload as {
      after?: { target_user_id?: unknown; cross_tenant?: unknown };
    } | null
  )?.after;
}

function roleChange(row: SentenceRow): Sentence {
  const phrase = ROLE_PHRASES[row.action];
  const after = roleChangeAfter(row.payload_json);
  const unnamed = (who: string) =>
    sentence({ ...row, target_id: "" }, `${phrase} ${who}`, "");
  // A user in another organization is not in this one's directory, so
  // <Person> could only show "Unknown" (#3400).
  if (after?.cross_tenant === true)
    return unnamed("a user in another organization");
  const target =
    typeof after?.target_user_id === "string" ? after.target_user_id : "";
  if (!target) return unnamed("a user");
  return {
    ...sentence({ ...row, target_id: target }, phrase, ""),
    person: true,
  };
}

// scim_audit_log.action and group_role_audit_log.change (#3412). The
// subject renders as "System", so each sentence ends with where the change
// came from. The target is the affected user. A SCIM delete only disables
// the user (internal/scim/store.go), so it does not read as a removal.
const SCIM_PHRASES: Record<string, string> = {
  "user.provision": "added the account of",
  "user.replace": "replaced the account details of",
  "user.patch": "updated the account of",
  "user.deprovision": "deactivated the account of",
  "user.reprovision": "reactivated the account of",
  "user.delete": "deactivated, on a delete request, the account of",
  tenant_last_admin_deprovisioned: "left no active admin by deactivating",
  "user.deprovision_refused": "refused a request to deactivate the account of",
  "user.address_change_refused":
    "refused a request to change the address of the account of",
};

// SCIM cannot re-enable a membership an admin removed, so these changes must
// not read as if the account were live. The flag is in the payload, which only
// a tenant admin receives.
const REMOVED_PHRASE =
  "updated, but left disabled as an admin had removed the membership, the account of";
const HELD_ACTIONS = ["user.replace", "user.patch", "user.reprovision"];

function scimPhrase(row: SentenceRow): string {
  const payload = row.payload_json as {
    detail?: { membership_removed?: unknown } | null;
  } | null;
  if (
    HELD_ACTIONS.includes(row.action) &&
    payload?.detail?.membership_removed === true
  )
    return REMOVED_PHRASE;
  return SCIM_PHRASES[row.action] ?? "recorded an event for";
}

// A group_role row records one mapping source starting or stopping to
// grant a role. The person may hold the role from another source either
// way, so neither phrase claims they gained or lost it.
const GROUP_ROLE_PHRASES: Record<string, string> = {
  grant: "started granting a role to",
  revoke: "stopped granting a role to",
};

// A change to the user named by target_id, which a SCIM row may lack.
function userChange(
  row: SentenceRow,
  phrase: string,
  suffix: string,
): Sentence {
  if (!row.target_id) return sentence(row, `${phrase} a user`, "", suffix);
  return { ...sentence(row, phrase, "", suffix), person: true };
}

// The role and detail.role_removed are in the payload, which only a tenant
// admin receives. A revoke row reads "removed" only when it says the person
// lost the role.
function groupRole(row: SentenceRow): Sentence {
  const via = "via a group mapping";
  let phrase = GROUP_ROLE_PHRASES[row.action];
  if (!phrase) return userChange(row, "recorded a role change for", via);
  const payload = row.payload_json as {
    role?: unknown;
    detail?: { role_removed?: unknown } | null;
  } | null;
  if (row.action === "revoke" && payload?.detail?.role_removed === true)
    phrase = "removed a role from";
  const role = payload?.role;
  return userChange(
    row,
    typeof role === "string"
      ? phrase.replace("a role", `the ${nounOf(role)} role`)
      : phrase,
    via,
  );
}

const FLAG_PHRASES: Record<string, string> = {
  "feature_flag.enable": "enabled",
  "feature_flag.disable": "disabled",
  "feature_flag.flip": "changed",
};

export const KIND_TEMPLATES: Record<AuditLogKind, Template | typeof GENERIC> = {
  // Authorization decisions are read telemetry; the generic sentence
  // names the action and the resource honestly.
  decision: GENERIC,
  evidence: (row) =>
    sentence(
      row,
      "submitted",
      "evidence record",
      row.action ? `(${humanizeAction(row.action)})` : "",
    ),
  exception: (row) =>
    row.action === "control_carried_forward"
      ? sentence(row, "carried the control link forward on", "exception")
      : lifecycle("exception")(row),
  sample: lifecycle("audit sample"),
  audit_period: lifecycle("audit period"),
  aggregation_rule: lifecycle("aggregation rule"),
  feature_flag: (row) =>
    sentence(row, FLAG_PHRASES[row.action] ?? "changed", "feature flag"),
  // A self-service account event: the target is the actor, so the
  // sentence names no record.
  me: (row) =>
    row.action in ROLE_PHRASES
      ? roleChange(row)
      : sentence(
          { ...row, target_id: "" },
          ME_PHRASES[row.action] ??
            `recorded "${
              humanizeAction(row.action) || "an event"
            }" on their account`,
          "",
        ),
  walkthrough: lifecycle("walkthrough"),
  framework_scope: lifecycle("framework scope"),
  taxonomy: lifecycle((row) => nounOf(row.target_type) || "taxonomy entry"),
  mapping_overlay: lifecycle("mapping overlay edge"),
  control_import: lifecycle("imported control row"),
  // The target is the framework version.
  // #3327: a rename or whole removal targets the framework.
  framework_import: (row) =>
    sentence(row, FRAMEWORK_PHRASES[row.action] ?? "changed", "framework"),
  risk: (row) => sentence(row, RISK_PHRASES[row.action] ?? "changed", "risk"),
  // #2136: `set`; #2406: `carry_over`, the prior version's target brought
  // forward on activation. The target is the framework version.
  posture_target: (row) =>
    sentence(
      row,
      row.action === "carry_over"
        ? "carried the previous version's posture target forward to"
        : "set the posture target for",
      "framework version",
    ),
  // #2172: the one action is `set`; the target is the member, named
  // by <Person> (#2466).
  module_access: (row) => ({
    ...sentence(row, "changed the module access of", ""),
    person: true,
  }),
  // #2450: the one action is `owner_changed`; the target is the vendor.
  vendor: (row) =>
    sentence(
      row,
      row.action === "owner_changed" ? "changed the owner of" : "changed",
      "vendor",
    ),
  // #3179: the one action is `carry_forward`; the target is the superseded
  // control, whose links moved to its successor.
  control_carry_forward: (row) =>
    sentence(row, "carried the links forward from", "control"),
  control_anchor_choice: (row) =>
    sentence(
      row,
      row.action === "no_fit" ? "confirmed no SCF fit for" : "mapped",
      "control",
    ),
  scim: (row) => userChange(row, scimPhrase(row), "via the identity provider"),
  group_role: groupRole,
};

function isKnownKind(kind: string): kind is AuditLogKind {
  return (AUDIT_LOG_KINDS as readonly string[]).includes(kind);
}

export function describeEvent(row: SentenceRow): Sentence {
  const t = isKnownKind(row.kind) ? KIND_TEMPLATES[row.kind] : GENERIC;
  return t === GENERIC || t === undefined ? genericSentence(row) : t(row);
}

// ----- grouping by day ------------------------------------------------

export type DayGroup<T> = { key: string; label: string; rows: T[] };

function localDayKey(d: Date): string {
  const yyyy = d.getFullYear();
  const mm = String(d.getMonth() + 1).padStart(2, "0");
  const dd = String(d.getDate()).padStart(2, "0");
  return `${yyyy}-${mm}-${dd}`;
}

// groupByDay buckets rows by the viewer's local calendar day of
// occurred_at, preserving input order (the endpoint returns newest
// first). Labels read "Today", "Yesterday", then a long date. An
// unparsable timestamp lands in an "Unknown date" group.
export function groupByDay<T extends { occurred_at: string }>(
  rows: T[],
  now: Date = new Date(),
  locale?: string,
): DayGroup<T>[] {
  const today = localDayKey(now);
  const y = new Date(now);
  y.setDate(y.getDate() - 1);
  const yesterday = localDayKey(y);

  const groups: DayGroup<T>[] = [];
  const byKey = new Map<string, DayGroup<T>>();
  for (const row of rows) {
    const d = new Date(row.occurred_at);
    const valid = Number.isFinite(d.getTime());
    const key = valid ? localDayKey(d) : "unknown";
    let g = byKey.get(key);
    if (!g) {
      let label: string;
      if (!valid) label = "Unknown date";
      else if (key === today) label = "Today";
      else if (key === yesterday) label = "Yesterday";
      else
        label = d.toLocaleDateString(locale, {
          weekday: "long",
          year: "numeric",
          month: "long",
          day: "numeric",
        });
      g = { key, label, rows: [] };
      byKey.set(key, g);
      groups.push(g);
    }
    g.rows.push(row);
  }
  return groups;
}
