# security-atlas — Domain Glossary

> Canonical domain terms. When code or documentation uses one of these terms, this is the meaning. When in doubt, this file wins.

This file is created lazily as terms are resolved during design work. Most of the canon lives under `Plans/canvas/` — this is the short index plus the precise definitions that don't have a single-paragraph home there.

## Own control ID (#3216)

The organisation's own identifier for a control (`ACME-01`): the first `external_refs` entry with `system: organisation` and `kind: reference`, computed by the SQL function `control_own_id` and served as `org_control_id`. It names the control first, with the **SCF code** second. An auditor's reference under another `system` is not one. See `docs/spec/control-bundle.md` §2.5.

## Control evaluation (slice 012)

The output of the **evaluation stage** (canvas §4.3) — the read-only engine that consumes the append-only evidence ledger and computes per-control state. Lives in `internal/eval`. Always:

- **Writes `control_evaluations`, never `evidence_records`.** The table is named `control_evaluations` (the issue spec's literal `control_state` is superseded). It is an **append-only evaluation ledger** — one row per evaluation run per `(control_id, scope_cell_id)`, latest-row-by-`evaluated_at` wins. Append-only is what makes point-in-time replay meaningful (an upsert "current state" table would destroy prior computed state) and matches the `evidence_audit_log` / `aggregation_rule_evaluations` precedent. Slice 016 (freshness read-model) and slice 020 (risk residual) consume this table by that name.
- **`result`** is the slice-002 `evidence_result` enum (`pass` / `fail` / `na` / `inconclusive`). Zero in-window evidence → `inconclusive`, never `fail` (absence of evidence is not evidence of failure). Any in-window `fail` → `fail`; any in-window `pass` (no fail) → `pass`. Manual attestations are the exception: only the latest one in the window counts (see **Attestation** below).
- **`freshness_status`** (`fresh` / `stale` / `no_evidence`) is orthogonal to `result`. Computed inline from raw `observed_at` + the control's `freshness_class` max-age (canvas §2.3) — the materialized freshness read-model is slice 016, which depends on 012. Out-of-window evidence never reaches the `result` computation.
- **Idempotent + replayable.** The computed columns are a deterministic function of the ledger slice; wall clock enters only as the freshness-window cutoff and the `evaluated_at` stamp, never the result. Deleting every `control_evaluations` row and re-running `Replay` reproduces identical computed state.
- **Live vs period-bounded.** `GET /v1/controls/{id}/state` is the slice-012 **live** entrypoint (per the AuditPeriod note below); `GET /v1/audit-periods/{id}/control-state` is slice 028's period-bounded entrypoint. The live path never reads `audit_periods`; both decide which evidence they see through **Evidence visibility** (below), each from its own **Vantage**.

## Attestation (#2111)

A person's signed statement that a manually operated control did or did not work, recorded as one `manual.attestation.v1` evidence record. Made from the control page's **Attest** button, which shows on `manual_attested` and `manual_periodic` controls. Always:

- **Pass or fail.** Schema 1.2.0 added `result` (`pass` / `fail`) and `fail_reason`, which a fail must have. A record with no `result` (every 1.0.0 and 1.1.0 attestation) is a pass. The record's ledger `result` is the attested one.
- **The latest attestation wins.** In the freshness window, only the latest attestation speaks for the attestation outcome: a later pass clears an earlier fail, and a later fail overrides an earlier pass. "Latest" is the greatest `observed_at`, then `ingested_at`, then record id, so equal timestamps resolve the same way every time. Automated evidence keeps "any fail in the window fails", so an automated fail still fails the control whatever the last attestation said.
- **Who attests.** A credential holding the control's **Owner role**, or the control's assigned **Owner**. The assigned Owner still needs a role that may attest (`control_owner`, `grc_engineer` or tenant admin); being named owner grants no role. A tenant admin who is neither is refused; only the admin flag (super admin, or an admin API key) attests any control. Since schema 1.4.0 the record carries `authorized_by` (`owner_role`, `assigned_owner` or `admin`) and `self_assigned_owner` (the assigned Owner made that assignment), and its `control_owner` scope names the Owner role only when the attestor holds it. Evaluate now is narrower: the assigned Owner or an admin.
- **Evaluated at once.** The attest handler writes the ledger directly, not through the message bus, so it evaluates the control itself as soon as the record lands. The control page shows "Evaluating…" until that state arrives, for at most 30 seconds.
- **Human only.** `actor_type` is always `human`; the handler never takes it from the request (AI-assist boundary).

Not a **Policy acknowledgment** (below), which records that a person read a policy version.

## Evidence freshness + drift (slice 016)

Two derived **leading indicators** (canvas §7.1) over the evidence pipeline. Read-only consumers of the immutable ledgers — they NEVER write or delete `evidence_records` / `control_evaluations` (invariant 2). Live in `internal/freshness`, `internal/drift`, `internal/freshnessdrift`.

- **`evidence_freshness`** is a materialized **current-state** read model — one row per `(tenant_id, control_id)`, **UPSERTed** on refresh. Carries the freshest evidence `observed_at`, the derived `valid_until` (= freshest `observed_at` + the control's `freshness_class` max-age), and a stored `is_stale` flag. Because it is UPSERTed current state it carries the **four-policy** RLS split.
- **`control_drift_snapshots`** is an **append-only** daily snapshot ledger — one row per refresh, latest-row-per-`(tenant_id, snapshot_date)` wins on read. Stores `controls_passing` + the `passing_control_ids` set. Append-only → **two-policy** RLS under FORCE (mirrors `control_evaluations` / `evidence_audit_log`).
- **"A control is passing"** (the drift definition) — worst-cell rollup: a control passes on a day iff EVERY applicable `(control, scope_cell)` tuple's latest evaluation that day is `result='pass'` AND `freshness_status='fresh'`. **Stale evidence does NOT count as passing** — canvas §2.3 says stale evidence drives the drift signal, so a control whose evidence decayed is drifting even with no `fail`. `delta = controls_passing(latest) − controls_passing(earliest)` over the window, signed.
- **The class → max-age mapping is defined once**, in `internal/eval` (slice 012's `freshnessMaxAgeTable`), exposed via the exported `eval.FreshnessMaxAge(class)`. Slice 016 reuses it — never redefines it.
- **Refresh triggers** (AC-4): a third durable JetStream consumer (`evidence_freshness_drift_worker`) on the slice-015 ingest stream refreshes on every evidence write; a daily 00:00 UTC `Scheduler` tick refreshes for time-based decay. Both run as the migrator role to enumerate tenants, then each tenant's refresh runs through app-role Stores under the tenant GUC.
- **Endpoints.** `GET /v1/evidence/freshness?bucket=class` → per-class fresh/stale distribution (`bucket=class` is the only supported bucketing in v1). `GET /v1/controls/drift?since=Nd` → signed delta + the controls that flipped out of passing, each with its last-passing date. Stale records are FLAGGED, never deleted — point-in-time audit replay is preserved (AC-6).

## Coverage (slice 008)

The graph-traversal result that answers "what is the relationship between a framework requirement and a tenant's controls?" — produced by joining `framework_requirements → fw_to_scf_edges → scf_anchors → controls.scf_anchor_id`. Always:

- **Two-hop, not recursive** — canvas §3 fan-out is bounded (req maps to 1–6 anchors; anchor maps to 1–8 reqs; controls anchored 1:1). No recursive CTE is needed; index-backed JOINs suffice.
- **Strength-aware** — each `(requirement, anchor)` row carries the STRM `relationship_type` + `strength` from `fw_to_scf_edges` (canvas §3.2). The handler returns these verbatim; weighted-sum coverage is computed upstream (slice 012's dashboard/eval territory).
- **Effectiveness-free in v1** — the `effectiveness` field that canvas §3.3 mentions for the dashboard is **deferred to slice 012**. Slice 008 returns anchors + controls, not effectiveness numbers. The wire format omits the field rather than emitting null, so slice 012 can add it without a breaking change.
- **`no_relationship` edges filtered out** — STRM stores "confirmed no overlap" as data (canvas §3.2). Coverage responses exclude these; they're surfaced only in the mapping-inspector UI (canvas §10), not the coverage view.
- **Catalog edges plus the tenant's overlay edges** — edges are read through `effective_fw_to_scf_edges`: the catalog's `fw_to_scf_edges` plus the caller tenant's **active** `fw_to_scf_overlay_edges` (#1798). Every coverage view (dashboard posture and trend, dashboard export, MCP program reads, the three routes below) counts a requirement reached through an overlay edge. Each edge row says where it came from in `origin`: `catalog`, or `overlay` for the organisation's own mapping. A retired overlay edge, or another tenant's, never counts.

Coverage queries hit three routes:

- `GET /v1/requirements/{id}/coverage` — given a framework requirement (UUID, `slug:version:code`, or `slug::code`), list anchors + controls + edges.
- `GET /v1/anchors/{id}/requirements` — given an SCF anchor (UUID or scf_id), list satisfied framework requirements (DB-backed replacement of the slice-006 in-memory placeholder).
- `GET /v1/controls/{id}/coverage` — given a tenant control (UUID), list the framework requirements its anchor satisfies.

All three accept optional `?framework_version=slug:version` to pin historical mappings. `?as-of=<timestamp>` is accepted-and-no-op in v1; slice 012 will activate it.

`?scf_release=<version>` is live on `GET /v1/anchors/{id}`, `GET /v1/anchors/{id}/requirements` and `GET /v1/requirements/{id}/coverage` (#1770), and the response's `scf_release` names the release used. On the anchor reads an SCF code resolves in that release, or in the current release when the parameter is absent; an unknown release and a code missing from the release are distinct 404s. Requirement coverage pins its anchors to the named release, or to the current release when the parameter is absent (#2203); an edge left on a legacy release on purpose is read only with `?scf_release=<that release>`. Control bundles name their release the same way, with `scf_release` in `control.yaml`. It is required whenever `scf_anchor_id` is an SCF code: without it, upload refuses the bundle and writes nothing (#1774). Writes never fall back to the current release; only reads do.

**RLS interaction:** `scf_anchors` has no `tenant_id` and no RLS. `framework_requirements` follows `frameworks` and `framework_versions` (#3218): a NULL `tenant_id` is bundled catalog data every tenant reads; anything else is an organisation's own requirement, visible only to that organisation. An edge in `fw_to_scf_edges` has no `tenant_id`; RLS shows it only to a caller who can see its requirement (#3251), in the table and in `effective_fw_to_scf_edges`. `controls` is tenant-scoped. A traversal across tenant boundaries of a bundled requirement returns the requirement + anchors but an empty controls list — this is the correct shape (canvas §3.5) and is enforced by Postgres RLS, not by app code. These traversals rely on RLS alone and take no tenant parameter (constitutional invariant 6). An explicit `tenant_id` predicate would be an allowed second leg, never the boundary ([ADR 0026](docs/adr/0026-tenant-id-predicate-is-a-second-leg-never-the-boundary.md)).

## Anchor fit (#1736)

How well a control's SCF anchor covers what the control does. Stored on the control as `controls.anchor_fit`, set from `anchor_fit` in `control.yaml`:

- **`exact`** — the anchor covers the control. The default; a bundle that omits `anchor_fit` is stored as `exact`.
- **`partial`** — the anchor covers the control's intent only in part.
- **`none`** — no SCF control fits. The anchor is the nearest catch-all (SOC 2 CC1 audit committee independence on GOV-09, for example), or the control has no anchor at all. This is ADR 0013's honest "unmapped".
- **`not_mapped_yet`** (#3214), shown as **Not mapped yet** — nobody has decided. There is work to do. The control has no anchor (one is refused) and needs no note. A reviewer can approve a control import row in this state.

`scf_anchor_id` may be absent only for `none` and `not_mapped_yet`. The two differ: `none` is a decision ("no SCF control fits", with a note saying why), `not_mapped_yet` is the absence of one.

`partial` and `none` require **`anchor_fit_note`**, which says what the anchor misses. The fit is a label, not a coverage input: framework credit still flows only through the anchor (see Coverage above), so an unanchored control (`none` or `not_mapped_yet`) satisfies no framework requirement. An anchored control can be credited for a requirement its anchor misses through a tenant overlay edge (#1735, #1798). The user-guide handling is in `docs-site/docs/framework-setup.md` ("Controls with no SCF equivalent").

## Active control (two definitions, on purpose)

Two queries count a tenant control as "active", and they differ deliberately (#1789 D3). Neither is a bug to fix to match the other.

- **For coverage** (`FrameworkPosture`, `internal/db/queries/dashboard.sql`) — any control with `superseded_by IS NULL`, whatever its `lifecycle_state`. Posture measures coverage by any defined control.
- **For SoA contradictions** (`ListFrameworkScopeContradictions`, `internal/db/queries/framework_scopes.sql`) — `lifecycle_state = 'active' AND superseded_by IS NULL`. A contradiction claims a working control sits behind an exclusion, so a draft or retired control does not count.

**Contradictions are evaluated against current evaluations.** On `GET /v1/framework-scopes/applicability?as_of=…` the decisions are those in force at `as_of`, but `contradiction` answers "would this exclusion be contradicted now". Both applicability GETs say so with `contradictions_evaluated_against: "current"` (#1789 D6).

## Risk treatment (#1746)

How the program has decided to handle a risk. `risks.treatment` is the `risk_treatment` enum, NOT NULL, and every create path (REST, MCP, web form, DB column default, generated aggregate parents) defaults it to `untreated`. No path ever defaults to a real decision.

| Value       | Meaning                                                | Required with it                                       |
| ----------- | ------------------------------------------------------ | ------------------------------------------------------ |
| `untreated` | No treatment decision yet (intake, not triaged).       | Nothing.                                               |
| `mitigate`  | Reduce the risk through controls or planned work.      | At least one linked control **or** linked action plan. |
| `transfer`  | Shift the risk to a third party (insurance, contract). | `instrument_reference` (policy number, SOW).           |
| `accept`    | Live with the risk.                                    | An **acceptance status** (below).                      |
| `avoid`     | Stop the activity that creates the risk.               | Nothing.                                               |

**Acceptance status** — `risks.acceptance_status`, the `risk_acceptance_status` enum, set exactly when `treatment = 'accept'` and NULL otherwise:

- `proposed` — acceptance pending sign-off. No accepter or expiry required.
- `approved` — signed off. Requires `accepter` and `accepted_until`, enforced by `ValidateTreatment` (`internal/risk/treatment.go`) and the `risks_accept_fields_required` CHECK.

**Acceptance lifecycle (#2105)** — treatment and acceptance are not record fields: `PATCH /v1/risks/{id}` refuses them, and they change only through transitions, each written to the risk audit log with its before and after:

| Transition         | From                       | To                                             | Who and what                                                                                                                                                                                            |
| ------------------ | -------------------------- | ---------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Change treatment   | any treatment but `accept` | `untreated`, `mitigate`, `transfer` or `avoid` | A risk writer. Validated as at create.                                                                                                                                                                  |
| Propose acceptance | any treatment but `accept` | `accept` (`proposed`)                          | A risk writer, with a justification and a proposed expiry. The proposer is recorded.                                                                                                                    |
| Approve acceptance | `accept` (`proposed`)      | `accept` (`approved`)                          | An approver, with `accepted_until` (may differ from the proposed expiry). The approver becomes the `accepter`. Never the proposer, unless [self-approval](#self-approval-2101) is on, and then flagged. |
| Reject acceptance  | `accept` (`proposed`)      | `untreated`                                    | An approver, with an optional reason.                                                                                                                                                                   |
| Revoke acceptance  | `accept` (`approved`)      | `untreated`                                    | An approver, with a required reason.                                                                                                                                                                    |

A risk with an acceptance proposed or approved changes treatment only by rejecting or revoking it first. A rejected or revoked acceptance leaves the risk `untreated`, so it counts as open exposure until its owner decides again; the audit row keeps the acceptance that was ended. A confirmed MCP `update_risk_treatment` proposal runs the same transitions, with the confirming person as proposer or approver.

**Open exposure** — a risk counts as open unless it is an `approved` acceptance. `untreated` risks and `proposed` acceptances stay open (`risk.IsOpenTreatment`, the `open_risk_financial_exposure` metric). `untreated` is never grouped with `avoid`.

## Risk lifecycle (#2107)

A risk is **open** or **closed** (`risks.status`, the `risk_status` enum, default `open`). Treatment says how an open risk is handled; status says whether the risk is still live at all.

| Transition | From     | To       | Who and what                                                                                                                                                                                          |
| ---------- | -------- | -------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Close      | `open`   | `closed` | A risk writer, with a **closure reason** (`not_applicable`: it no longer applies; `merged`: another risk now covers it; `realised_and_handled`: it happened and was dealt with) and an optional note. |
| Reopen     | `closed` | `open`   | A risk writer. The closure is cleared; the audit row keeps it. A closed risk takes no treatment or acceptance transition (409) until it is reopened.                                                  |

Both are written to the risk audit log (`closed`, `reopened`). A closed risk keeps its record, links and history, and is still readable at `GET /v1/risks/{id}`. It is left out of the register list and its count (unless `?include_closed=true`, the register's **Show closed**), the heatmaps and org-unit rollups, the dashboard's and board pack's top risks, the review calendar, and aggregation-rule candidates: closing a child takes it out of its meta-risk at the next evaluation, which the close itself runs. The board brief keeps a risk closed after the brief's date, because it was open then. A parent counts as a roll-up only while it has an open child: once its children are all closed, the parent is listed and ranked itself. The export carries every risk with its `status` and `closure_reason`.

**Hard delete** (`DELETE /v1/risks/{id}`) is admin-only, at the handler and in the OPA policy. It is for a record that should never have existed; closing is how anyone else retires a risk. The delete writes a `deleted` row to the risk audit log, which has no foreign key to `risks` and refuses DELETE, so the row outlives the risk.

## Risk hierarchy links (#1748)

Risks roll up through the `risk_aggregations` join table (parent → child, many-to-many). A risk can have several parents and several children.

**Parent risk** — a risk that other risks roll up to, such as an enterprise risk that team findings evidence. Any existing risk at `org` or `company` level can be a parent: children are attached through `POST /v1/risks/{id}/children` (or the `link_child_risks` MCP proposal), or created with it by `POST /v1/risks/aggregate` and by an aggregation rule's meta-risk.

**Child risk** — a risk linked under a parent. Its level must be strictly below the parent's (`team` < `org` < `company`), it must be scored on the 5x5 grid, and it can be neither the parent nor any of the parent's ancestors (a cycle is refused with 409). Org units are not compared: a child may come from any team. A link is `manual` (attached by hand, `rule_id` NULL) or `rule` (made by an aggregation rule). Detaching a child (`DELETE /v1/risks/{id}/children/{child_id}`) deletes neither risk.

**Roll-up severity** — the parent's severity computed from its children with a severity function (`max`, `weighted_max`, `sum`): the one stored on the parent's `inherent_score`, else `max`. It is computed on read and never stored. It sits beside the parent's **assessed severity**, the score the parent was given itself (`inherent_score`), which linking and unlinking never change. When the roll-up is higher than the assessed severity, the API sets `exceeds_assessed` and the risk detail page flags the parent for review. Children without a 5x5 score do not count toward the roll-up.

## Risk category (#1745)

**Risk category** — the organisation's own classification of a risk, one per risk. Categories are **organisation-owned**: each tenant has its own set in `org_risk_categories` (RLS-isolated), and a risk references one of its own tenant's categories through `risks.category_id`. That reference is the only record of a risk's category; the fixed `risk_category` enum it replaced was dropped in #1819. Every tenant starts with seven seeded categories whose slugs are the old enum values (`confidentiality`, `integrity`, `availability`, `privacy`, `regulatory`, `operational`, `financial`), so a client sending one of those slugs behaves as before. The API takes a category by slug, id, or display name. The slug is immutable; the name and description can be renamed.

**Archived category** — a category taken out of use without losing history. Risks already on it keep it and read normally, and can be moved off it, but no new risk or move can be assigned to it. Archived categories are hidden from pickers and lists unless `include_archived` is asked for. The default cannot be archived. A category in use is archived, not deleted: delete is only for a category no risk or rule uses.

**Default category** — the one category per tenant (`is_default`) that an aggregation meta-risk falls back to when none of its scored children has an active category. Exactly one exists per tenant; `operational` is the seeded default, and any active category, custom ones included, can be made the default. The risk form opens on it.

## Theme (#1811)

**Theme** — a free-form tag on a risk (`risks.themes`, lowercase slugs) that cuts across categories and org units, such as `access-control`. Aggregation rules target a theme to roll matching risks into a meta-risk. A risk can carry several themes.

**Built-in theme** — one of the ten platform defaults (`ownership`, `tech-debt`, `access-control`, ...), stored once with no tenant (`org_themes.tenant_id` NULL) and visible to every tenant. Built-ins cannot be renamed or deleted.

**Organisation theme** — a theme a tenant adds beside the built-ins, visible only to that tenant. Its name must be unique across the built-ins and the tenant's own themes. A rename rewrites the name on every one of the tenant's risks and aggregation rules in one transaction; a delete is refused while any risk or rule uses it.

## Owner and Owner role (#2129)

**Owner** — the person accountable for a record: always a user of the record's own tenant, never free text or a role. A control's owner is the user "assign owner" sets (`control_owner_assignments`, #2128); a risk's and a vendor's is `owner_user_id` (#2129). Setting one checks the user is active in the tenant (422 otherwise) and writes an audit row: a risk's `fields_changed` row, a vendor's `vendor_owner_update` row in `me_audit_log`. The API returns the owner as a user id, which the web app shows by name.

**Owner (unlinked)** — the free text a risk (`treatment_owner`) or vendor (`owner_user`) carried before owners were users, when no single user matched it. The #2129 migration linked text equal to exactly one active user's name or email (ignoring case) and left the rest, including names two users share, as unlinked text. It is display-only, returned as `owner_unlinked`, and shown with a prompt to pick the user it names; picking one clears it. A record with an owner has no unlinked text.

**Owner role** — a role, not a person: the role that owns a **policy** (`policies.owner_role`), and a control's **default owner role** from its manifest (`owner_role`), shown beside the control's Owner. A user counts as a policy's owner while they hold its owner role.

## Exception (slice 021)

A time-bounded, scope-bounded waiver of a control's normal evaluation. Always:

- **Scoped** — applies only to scope cells matching `scope_cell_predicate` (slice-017 JSON-AST shape; reuses `scope.Evaluate`).
- **Time-bounded** — `expires_at` is required, max **365 days** from creation. **Auto-renewal is forbidden** (P0 anti-criterion).
- **Logged** — every state transition writes one row to `exception_audit_log` (append-only). Auto-expiry is not silent.

States (canvas §6.3):

- `requested` — initial state. Set by `POST /v1/exceptions`.
- `approved` — governance approval recorded. `approved_by` populated. **Approval is not the same as activation** — the effect doesn't take hold until `active`.
- `denied` — terminal. To revisit, file a new exception.
- `active` — the effect is in force from `effective_from` until `expires_at`. The evaluation engine records the result `excepted` for every control × scope cell the predicate covers, whatever the evidence says (#2112). The whole-tenant evaluation (a control that resolves to no scope cells) is covered only by a predicate that matches every cell.
- `expired` — terminal. Set by daily auto-expiry job when `expires_at < now()` for a row in `active`. The engine stops honouring an exception at `expires_at` without waiting for the job, so the next evaluation is the normal result; the sweep also re-evaluates the control once it commits (#2269).

**`excepted`** is a control evaluation result beside `pass`, `fail`, `na` and `inconclusive`. It is never a pass: it is not displayed as one (the controls list reads "Excepted") and it is not counted as one in drift, effectiveness, residual risk or any pass count. In a worst-state rollup across cells or controls it ranks below `fail` and `inconclusive` and above `pass`. Framework posture counts an excepted control as covered (now and in the 90-day baseline) and reports the share of requirements covered only by exception separately, as `covered_by_exception_pct`. A control counts as resting on an exception when one of its scope cells is `excepted` in its latest evaluation run, so a cell that no longer applies stops counting (#2269). Activating, revoking or expiring an exception re-evaluates its control under trigger `exception_change`. The OSCAL assessment results carry an excepted cell as a risk-accepted observation linked to the exception, never as a finding. Evidence can never carry it (`evidence_records_result_not_excepted`).

Allowed transitions:

```
requested → approved   (approver-role required; segregation of duties: approver != requester)
requested → denied     (approver-role required; segregation of duties: approver != requester)
approved  → active     (operator action; sets effective_from)
active    → expired    (system; daily cron tick)
active    → revoked    (approver-role required; a reason is required; #2113)
```

No other transitions. `denied`, `expired` and `revoked` are terminal.

- `revoked` — terminal. An approver ended the active exception before `expires_at`, with a reason recorded on its audit row (`revoked_by`, `revoked_at` on the exception). `expires_at` keeps the window that was granted. The engine reads only `active` exceptions, so the control returns to its normal result; revoking re-evaluates it as soon as the change commits (#2269).

In the app, an exception is requested from its control (`/exceptions/new?control_id=…`) and carried through its life on `/exceptions/{id}`. The request's scope is never a null predicate: the scope picker's null means an unfinished choice, and the API refuses it, because a stored null would match every cell. The whole control is `{"op":"true"}`.

**`compensating_controls`** is a `TEXT[]` — free-form descriptions of what's being done instead. NOT an FK to `controls` (because compensating mitigations are often informal: "weekly manual review by SRE on-call until IAM federation lands"). A future slice can add `compensating_control_ids UUID[]` if a structured link becomes useful.

**Segregation of duties** — `approved_by` MUST differ from `requested_by`, compared by person, unless the organisation allows [self-approval](#self-approval-2101). See ADR 0024.

**Calendar surface** — `GET /v1/exceptions/expiring?within=30d` powers the "Upcoming items" dashboard panel (canvas §6.3, dashboard mockup).

## Self-approval (#2101)

An approval made by the person who requested it: the submitter of a policy or framework scope, the requester of an exception, or the proposer of a risk acceptance. Refused by default. Approvals require a second person, and only a person (never an API key, OAuth client or bootstrap credential) approves.

An organisation may turn on **Allow self-approval** (`tenants.allow_self_approval`; admin-only; changing it takes a web sign-in; every change written to the audit log). While it is on, the requester may approve their own record, and the record is flagged `self_approved` and shown as **Self-approved** in the UI, the exports and the audit log. The setting relaxes only "same person": a machine credential still never approves. One rule decides every approval (`internal/approval`); see [ADR 0024](docs/adr/0024-approvals-require-a-second-person.md).

## Action plan: Completed and Verified (#2108, #2109)

An action plan moves `draft → in_progress (⇄ blocked) → completed → verified`. The last two states say different things:

- **Completed** — the plan's owner says the work is done. A person sets it (`PATCH /v1/action-plans/{id}`, Mark complete) and can reopen it to `in_progress`. Completed is a claim, not proof.
- **Verified** — the work is shown to have closed the gap. How a plan gets there depends on whether it has linked controls:
  - **With linked controls**, the platform verifies it. After every control evaluation, a completed plan whose linked controls all pass their latest evaluation becomes verified, and a verified plan with a linked control that no longer passes returns to completed. "Passes" means every cell of the control's most recent evaluation run is `pass`; `excepted` is not a pass, and a control never evaluated does not pass. No person or API key makes either move: the audit row names the system actor `system:action-plan-verification`, and the database refuses `verified → completed` outside the evaluation path.
  - **With no linked controls**, an approver verifies it by hand (`POST /v1/action-plans/{id}/verify`); the plan's owner never can.

**Completed · linked controls still failing** is how the plan page and the controls' and risks' linked-plan lists show a completed plan whose linked controls do not all pass yet (`controls_failing: true` in the API). It is still `completed`; the next evaluation in which they all pass verifies it.

## Decision Log (slice 055)

A **Decision** captures a non-compliance operational or architectural
tradeoff — "shipping MVP, deferring SAML to v1.2", "skipping IaC because
the tool sunsets Q3". Distinct from an Exception (canvas §6.7): an
Exception is a formal, scoped, time-bounded bypass of a specific control;
a Decision is the broader rationale record. The two are linkable —
together with Risks and Controls they form the audit narrative chain.

- **Human-authored** — `decision_maker` and `decided_at` are required and
  human-set. There is no AI auto-creation path (P0 anti-criterion). AI may
  draft `narrative` / suggest `constraints` tags, but a human owns the
  record.
- **`decision_id`** — the tenant-visible identifier, format
  `DL-YYYY-MM-DD-NNNN` where the date is `decided_at`'s calendar date and
  `NNNN` is a zero-padded per-tenant, per-day sequence. Unique within
  tenant (`UNIQUE (tenant_id, decision_id)`).
- **Linkable** — four separate M:N link tables (`decision_risks`,
  `decision_controls`, `decision_exceptions`, `decision_scope_predicates`,
  all from slice 052). Linkage is idempotent. A link to an entity in
  another tenant returns **404** (existence-leak prevention, P0).
- **Logged** — every mutation (`PATCH`, supersede, cross-tenant link
  attempt, overdue-notification emission) writes one row to
  `decisions_audit` (append-only; slice 055 migration `_030`). The audit
  row for an `overdue_notified` action is the authoritative
  "already notified" marker — the daily job checks for it before emitting.

States (`decision_status` enum, slice 052):

- `active` — initial state. Set by `POST /v1/decisions`.
- `revisited` — reviewed at its `revisit_by` date without being changed.
- `superseded` — terminal. Pairs with the `superseded_by` FK to the
  replacement decision. The old decision is **never deleted** (P0
  anti-criterion) — the auditor trail is preserved.
- `expired` — terminal. The decision's relevance has lapsed.

**Supersession** — `POST /v1/decisions/{id}/supersede` takes
`{superseded_by: <existing decision UUID>}`. The replacement decision must
already exist (a separate `POST` first). Sets the old decision to
`superseded`, populates `superseded_by`, writes a `decisions_audit` row.

**`revisit_by`** is an optional hint date, not a gate (contrast with the
Exception's hard `expires_at`). Decisions with `revisit_by < today AND
status = 'active'` surface in `GET /v1/decisions/overdue`. A daily
background job emits **one** in-app notification per overdue decision to
its `decision_maker` — never repeated (P0 anti-criterion).

**`audit_narrative_opt_out`** — a per-decision boolean (slice 055
migration `_030`, default `false`). When `true`, the decision is excluded
from OSCAL SSP narrative emission. Per-decision rather than per-tenant
because opt-out is a per-record judgement; a tenant-config table is not
warranted by v1.

**OSCAL narrative** — decisions linked to in-scope controls appear in the
SSP export (slice 030) as `<remarks>` blocks, format:
`[DL-id] {title} ({decision_maker}, {decided_at}) — Linked risks: {ids}.
Revisit: {revisit_by or "n/a"}.` Slice 055 ships the emission function
(`internal/decision` exported, unit-tested); slice 030 calls it. Decisions
are audit **context**, not compliance artifacts (canvas §6.7, invariant 8).

## License posture (slice 050)

The project is licensed **Apache 2.0** — the canonical instance of the "permissive license" the canvas §1.2 thesis requires. Permissive matters because the platform is designed to be embedded in commercial deployments (the disqualification of OpenGRC at canvas §1.2 turns specifically on its CC BY-NC-SA license being incompatible with that goal). Copyleft alternatives (AGPL) were considered and rejected because they would block the same embedded-in-commercial-deployments use case the platform targets. Open-question #3 (`Plans/canvas/11-open-questions.md`) is resolved by slice 050.

Bundling posture for third-party catalogs (CLAUDE.md "Licensing constraints"):

- **SCF** — free standard license, but slice 050 does NOT bundle pre-built SCF data in release artifacts (open-question #1 resolution, consistent with slice 006's "users import their own" model).
- **CCM / CAIQ / SIG** — never bundled; opt-in import only. The platform ships the machinery, the operator provides the file.
- **HECVAT** — free; bundleable when a slice has a reason to.
- **OpenGRC code** — never copied; CC BY-NC-SA is incompatible with our license. Concepts and patterns may inform our own implementation.

## Policy (slice 022)

A governance document — title, version, body_md, owner_role, approver_role, linked_control_ids — that references the controls it governs (canvas §2.6). The inverse of "controls implement policies"; a policy without a linked control is a Word doc, and a control without a linked policy is engineer cargo culting.

States (canvas §2.6):

- `draft` — initial state. Set by `POST /v1/policies`. May be orphan (no linked controls); a warning surfaces on read but no transition is blocked.
- `under_review` — submitted for governance approval. Set by `PATCH /v1/policies/{id}/submit`.
- `approved` — governance approval recorded. `approved_by` + `approved_at` populated. Set by `PATCH /v1/policies/{id}/approve`. **Approval is not the same as publication** — the effective_date is set on publish, not approve.
- `published` — the policy is in force. Each call to `POST /v1/policies/{id}/publish` creates a **new versioned row** with `predecessor_id` pointing at the prior version; the prior version simultaneously transitions to `superseded` (single transaction). The first publish has `predecessor_id = NULL`.
- `superseded` — replaced by a newer version. Terminal for that row. The version chain (read via `GET /v1/policies/{id}?versions=true`) walks `predecessor_id` to surface the full history.

Allowed transitions:

```
draft        → under_review   (operator action)
under_review → approved       (approver-role required; cred.IsApprover || cred.IsAdmin)
approved     → published      (approver-role required; orphan-publish blocked; creates new row + supersedes prior)
published    → superseded     (system; happens atomically when a newer version publishes)
```

No other transitions. `superseded` is terminal for that row; revisions continue on the newer row.

**Versioning** — every publish creates a NEW row referencing its predecessor via the self-FK `(tenant_id, predecessor_id) → (tenant_id, id)`. The chain stays within tenant (composite FK enforces it). The `version` column is operator-supplied semver text (e.g. `1.0.0` → `1.1.0`); the application does not auto-bump.

**Orphan policy** — a policy whose `linked_control_ids` is empty is an "orphan". The API:

- Surfaces a `warning: orphan_policy` flag on every read response (AC-7).
- **Blocks publication** of an orphan policy — `POST /v1/policies/{id}/publish` returns 409 if `len(linked_control_ids) == 0`. Anti-criterion P0 ("Does NOT permit publish without linked controls").
- Allows `draft` and `under_review` to remain orphan (the warning is the signal; the user resolves it before requesting approval).

**`linked_control_ids[]`** is a `UUID[]` column. Postgres does not natively enforce per-element array foreign keys, so the application validates the IDs against `controls` at write time (cross-tenant IDs return 400). The column shape matches canvas §2.6 verbatim.

**`source_attribution`** — `community_draft` (agent-authored, ships with the platform; see the 5 stock policies under `policies/stock/`), `tenant_authored` (user-written), or `vendor_provided` (future — third-party policy library imports). Mirrors slice 007's `crosswalk.source_attribution` pattern.

**`effective_date`** — `DATE NULL`. Set on publish (operator-supplied; defaults to the publish-day UTC date when omitted). Null in `draft`, `under_review`, `approved`.

**Approver role gate** — `under_review → approved` and `approved → published` BOTH require `cred.IsApprover || cred.IsAdmin` (slice 034 credential flag). Publish is gated because it creates an audit-binding artifact; defense-in-depth.

**PDF render** — `GET /v1/policies/{id}/pdf` returns a real PDF (not a stub) rendered via chromedp from the markdown body. Magic-byte test (`%PDF-` at offset 0) is the assertion shape.

**Stock policy bundle** — exactly 5 policies under `policies/stock/`:

| File                             | Title                       | Linked SCF anchors           |
| -------------------------------- | --------------------------- | ---------------------------- |
| `information-security-policy.md` | Information Security Policy | `GOV-02`, `GOV-05`, `RSK-02` |
| `access-control-policy.md`       | Access Control Policy       | `IAC-01`, `IAC-04`, `IAC-12` |
| `vendor-management-policy.md`    | Vendor Management Policy    | `TPM-02`, `TPM-14`, `TPM-10` |
| `incident-response-plan.md`      | Incident Response Plan      | `IRO-08`, `IRO-14`, `IRO-02` |
| `change-management-policy.md`    | Change Management Policy    | `CHG-02`, `CFG-04`, `CHG-03` |

Exactly 5 — never 6, never 4 (constitutional anti-pattern: "policy template libraries dressed as a feature"). The CLI `atlas-cli policy seed-stock --tenant-id=...` loads these markdown files, resolves the SCF anchor codes in the SCF release each file declares (`scf_release`, #1772) to the controls bound to those anchors, and INSERTs them as `draft` rows with `source_attribution = 'community_draft'`. Missing anchors warn + drop the link (the warning surfaces under AC-7 if all links resolve empty).

## AuditPeriod (slice 028)

A tenant-scoped, framework-scoped time window over which an auditor evaluates compliance, with a freezing primitive that pins the evidence-universe horizon. Always:

- **Per-(tenant × framework_version)** — the FK targets `framework_versions(tenant_id, id)` so a SOC 2 Q2 freeze and an ISO 27001 Q2 freeze are independent rows. Composite FK blocks cross-tenant linkage (slice 002 D3).
- **Two-state lifecycle** — `open` (default on create) → `frozen` (terminal-for-content; metadata edits still rejected). There is no `closed` or `archived` state in v1; canvas §8 promises one frozen state and we keep it minimal.
- **`name`** is the human-facing handle (`"SOC 2 2026 Q2"`); UNIQUE per `(tenant_id, name)` NULLS DISTINCT. This stands in for the canvas-§8.3-mentioned `audit_id` until an `Audit` parent primitive ships (likely the OSCAL Assessment Plan slice).
- **`frozen_at`** is set on the freeze call; until then it is `NULL`. The append-only evidence ledger makes freezing cheap — we shift the read horizon (`observed_at <= frozen_at`, and `ingested_at <= frozen_at` so a backdated record written after the freeze stays out, #1699), no snapshot tables (canvas §8.4 verbatim; constitutional anti-criterion P0).
- **`frozen_hash`** is the content commitment computed at freeze time. Inputs and canonical form are pinned in [ADR 0003](docs/adr/0003-audit-period-freeze-hash-inputs.md): `sha256(canonical_json({audit_period_id, period_start, period_end, framework_version_id, evidence_record_ids_sorted, control_ids_sorted}))`. `frozen_at` is NOT in the hash inputs — that lets AC-7 ("freezing the same content twice produces the same hash") hold.
- **`frozen_by`** records the actor (slice 003 `key_<32hex>` for now; slice 034 OIDC subject post-graduation).
- **Live evaluation isolation** — control-state queries that are NOT period-bounded (i.e., the future slice 012 path) do NOT join `audit_periods`. Period-bounded vs live is determined by _which endpoint the caller hits_. `GET /v1/audit-periods/:id/control-state` is the period-bounded entrypoint; `GET /v1/controls/:id/state` (slice 012 future) is the live entrypoint. AC-5 holds because the live path never reads `audit_periods`, not because the two paths share no code: both read evidence through **Evidence visibility**, from a live and a period **Vantage** respectively. `TestLiveEvaluation_UnaffectedByFreeze` holds the isolation.
- **Population attachment (AC-4)** — slice 026 already added `populations.frozen_at` and uses `observed_at <= COALESCE(frozen_at, 'infinity')`; #1699 applies the same bound to `ingested_at`. Slice 028 adds `populations.audit_period_id` (NULLABLE composite FK to `audit_periods(tenant_id, id)`) and, on freeze, stamps `populations.frozen_at = period.frozen_at` for all populations whose `audit_period_id = period.id`. This is a write-once stamp: once a population's `frozen_at` is set, slice 026's existing query path enforces the horizon.
- **Mutation rejection (AC-6)** — `Store.Freeze` is the only path that mutates `audit_periods` after creation, and it is guarded by `WHERE status='open'` in the SQL. Re-freezing returns `ErrAlreadyFrozen` (HTTP 409). No update path exists for frozen rows.
- **Audit log** — `audit_period_audit_log` is append-only (SELECT + INSERT policies only under FORCE ROW LEVEL SECURITY; slice 011 / 013 / 026 / 035 / 036 pattern). Captures `period_created`, `period_frozen`, `freeze_rejected_already_frozen`, `population_attached`.

Routes:

```
POST   /v1/audit-periods                            create (status=open)
GET    /v1/audit-periods                            list for current tenant
GET    /v1/audit-periods/{id}                       get one
POST   /v1/audit-periods/{id}:freeze                AC-2; 409 on re-freeze (AC-6)
GET    /v1/audit-periods/{id}/control-state?control=...   AC-3 frozen-horizon read
POST   /v1/audit-periods/{id}/populations/{popID}   AC-4 attach + stamp frozen_at if period is frozen
```

P0 anti-criteria: no `evidence_records` snapshot table; no retroactive mutation of frozen rows (UPDATE guard); content-derived hash with no random salt (re-hash idempotence).

## Evidence visibility (in design, `isa/evidence-visibility.md`)

The answer to "which evidence records does control C see, from vantage V". One rule, decided in one place, for every reader of evidence for a control: evaluation, replay, audit-period control state, sample populations, summaries, citations, control detail, checklist, portfolio, freshness and auditor authorization. Always:

- **Three ways a record reaches a control.** It names the control (`control_id`); it carries the control's id as its `control_ref` and is not of a routed kind; or it names no control and is of an unbound kind the control's evidence queries declare (ADR 0028 decision 9).
- **Kinds as of a date.** Which kinds are routed depends on the routing cutover. A frozen period and a population read the kinds in force at their anchor, so a pinned read is the pre-cutover read (#2924 D6). A replay of an instant uses today's kinds (#2924 D5, deliberate).
- **One clock.** Every horizon is a database-clock instant, the same clock that stamps `ingested_at` and `frozen_at` (#3038).
- **Not exceptions, not control state.** Which exceptions are in force at T, and which evaluation row is a control's latest state at T, are separate questions that reuse the **Vantage** without belonging to this rule.

Not **Coverage** (above), which asks whether a control is mapped and evidenced at all, not which records it sees.

## Vantage (in design)

The point from which **Evidence visibility** is read. Exactly one of:

- **Live** — no horizon; what the platform shows now.
- **Instant T** — everything observed and ingested by T. Evaluation reads live state as the instant "now" and a replay as an earlier instant.
- **Period at a revision** — a frozen audit period's horizon (`frozen_at`) plus the records that freeze revisions up to that revision amended in (#1742). An open period reads as **Live**.
- **Population** — a sample population's horizon, anchored on the earlier of its creation and its freeze.

A period or population vantage may be **auditor-scoped**: it reaches a control by `control_id` and unbound kind only, never by `control_ref`, so an auditor sees exactly the set their authorization was decided over (#2470 D2). Whether every reader of one frozen period should agree on this is an open claim (ISC-3 of `isa/evidence-visibility.md`).

_Avoid_: "view" (collides with SQL `VIEW`), "horizon" (that is the instant a vantage carries, not the vantage).

## Policy acknowledgment (slice 023)

An affirmative, per-user attestation that a published policy version has been read and accepted. Always:

- **Per-(user × policy_version_id)** — the FK targets the policies row id, not a "logical id". When publish creates a new row with a new id, acks of the prior row do not satisfy the new row (anti-criterion P0-3). Each policy publish forces re-acknowledgment.
- **Annual recurrence** — an ack older than 365 days is treated as expired; the task reappears in `/v1/me/acknowledgments`. Computed at read time (no cron). Canvas §2.3's `annual` evidence freshness class (400 d) governs _evidence_ `valid_until`; 365 d governs _task reappearance_, which is canvas §2.6's "attest annually" reading.
- **First-class evidence** — every ack emits one `policy.acknowledgment.v1` evidence record through the slice-013 ingest service (invariant 9). The record's `control_id` is the non-UUID string `policy:<policy_id>:v<version_id>` so the ledger stores it as `control_ref` only; SCF anchor for the kind is `GOV-05` (matching `manual.attestation.v1`). Since #2832 the payload also snapshots the policy's `policy_title` and `policy_version` at acknowledgement time, which the stock checks cc1_5, cc5_3 and cc7_4 key on.
- **Role-gated** — a user sees a policy in their pending list iff their ack labels (`authz.AckRoleLabels`: live roles, never a session's role claim) intersect the policy's `acknowledgment_required_roles[]` OR the credential is `IsAdmin`. Any member with a live role may acknowledge, for themselves only (#2524); a machine credential (an unbound key) is refused with 403 (#2586).
- **Audience** — `acknowledgment_required_roles[]` is chosen from the five canonical roles plus `everyone`, which every member (any live role) matches (#2524). New policies, and policy files on the admin import (#2586), are refused any other value; a free-text value from before (e.g. "employee") still reads, flagged "unrecognised audience" in the UI, and matches no one.
- **Rate at read time** — `GET /v1/policies/{id}/acknowledgment-rate` returns `{numerator, denominator, percent}`. Denominator = distinct active users in the tenant holding a live `user_roles` row the audience names, or any live role when the audience is `everyone` (#2586): the same rows the authz engine resolves, so the roster is the set allowed to acknowledge. Numerator = denominator users with a fresh ack (≤365 d) of the current published version. `percent = null` when denominator = 0 (vs returning `0` which would mis-imply non-compliance).
- **Idempotency** — the ack endpoint derives an idempotency key over `(user_id, policy_version_id, day_bucket)`; double-clicks within a day deduplicate; a re-ack 365 days later produces a fresh evidence record.

Routes:

```
GET  /v1/me/acknowledgments                    (auth required; lists pending for current user)
POST /v1/policies/{id}/acknowledge             (auth required; 409 if id resolves to non-published row)
GET  /v1/policies/{id}/acknowledgment-rate     (auth required; numerator/denominator/percent)
```

P0 anti-criteria: anonymous ack rejected (slice 034 cred required); stale acks not counted; superseded-version ack does not satisfy current.

## Tenancy (ADR 0023)

- **Tenant** — the isolation boundary for all organisation data. Every control, risk, piece of evidence, policy and setting that belongs to an organisation belongs to exactly one tenant, and no tenant can see another's. Shared catalog data (frameworks, SCF anchors, crosswalk mappings) belongs to no tenant. In user-facing copy on a single-tenant install, the tenant is "your organisation".
- **Single-tenant install** — an install that holds exactly one tenant: the default, and how almost every adopter runs security-atlas. It is meant to be one where nobody chooses, enters or sees a tenant and everything happens in the bootstrap tenant; parts of the CLI and admin UI still ask for a tenant ID until #1758 is complete.
- **Multi-tenant install** — an install that holds two or more tenants, so users choose which organisation they are working in. An operator opts into it deliberately; once an install is multi-tenant it does not go back.
- **Bootstrap tenant** — the one tenant created when the install is first set up. On a single-tenant install it is the organisation; on a multi-tenant install it is the first of several.

## Modules (in design)

- **Module** — a top-level product area that a tenant switches on or off as a whole, such as Risk, Third-party risk, Policies, Questionnaires or Personnel security. _Avoid_: area, section, app.
- **Core module** — a module that is always on because the platform's spine depends on it: Controls, Evidence, Frameworks and the SCF catalog, Scopes and framework scopes, Audit periods, Dashboard, and Settings & admin.
- **Optional module** — a module a tenant can switch off: Risk, Third-party risk, Policies, Questionnaires, Personnel security, Exceptions and Board reporting.
- **Feature** — a smaller switch inside one module, such as risk hierarchy inside Risk. A feature is on only when its module is on. _Avoid_: sub-module.
- **Switched off** — the state of an optional module whose screens and API are hidden from everyone in the tenant. Its data is kept unchanged, and switching the module back on restores it. _Avoid_: disabled, deleted, archived.
- **Module access** — the set of modules one member of a tenant may use. It says _where_ the member can work; the member's role says _what_ they can do there. Module access never reaches beyond the modules the tenant has switched on. Admins always have every switched-on module, and auditors are scoped by their audit periods instead.
- **No access** — the state of a module that is switched on for the tenant but outside one member's module access. It is hidden from that member only. _Avoid_: forbidden, locked.

## User-tenant membership (slice 141, in design)

Multi-tenant login enumeration. The `user_roles(tenant_id, user_id, role)` table is RLS-tenant-scoped — cross-tenant "which tenants does this user belong to?" queries fail under `atlas_app` without a pre-set tenant GUC. To break the chicken-and-egg at OIDC callback time, slice 141 adds:

- **`user_tenants(idp_issuer, idp_subject, tenant_id, joined_at)`** — a NON-RLS global mapping table. Read by exactly ONE code path: the OIDC callback's tenant-enumeration step.
- **`atlas_auth` Postgres role** — minimal-privilege role granted SELECT on `user_tenants` ONLY. Used by the session-init code path; never by domain handlers. Does NOT have BYPASSRLS.
- **Sync invariant** — every insert/delete into `user_roles` writes the corresponding `user_tenants` row. Maintained via Go application code under transaction; an integrity sweep job verifies parity.

Why a separate table (not BYPASSRLS on `user_roles`, not iterate-all-tenants): vCISO targets 1-50 clients today but the platform is OSS and SaaS-shape deployments will appear; iterate-all-tenants caps at ~100 tenants per login. The `atlas_auth` role narrows the cross-tenant privilege to a single purpose-built table vs blanket BYPASSRLS.

## Session current-tenant model (slice 141, in design)

The session row models "currently-active tenant", not "tenant bound at issuance".

- **`sessions.current_tenant_id`** replaces the slice-034 `sessions.tenant_id` column. RLS GUC `app.current_tenant` is set from this column on every request.
- **Mutable mid-session via the header tenant switcher.** User flipping in the header updates this column + records a row in `session_tenant_switches`.
- **`session_tenant_switches(session_id, from_tenant_id, to_tenant_id, switched_at, switched_by)`** — append-only audit-log table. Surfaces in the slice-124 unified audit-log aggregator as the 10th `kind` value `session_tenant_switch`.
- **Available-tenant freshness** — every request that renders the header picker queries `user_tenants` for the caller's `(idp_issuer, idp_subject)` at render time. Indexed single lookup; not cached at the session level. Means: tenant added to user mid-session → next request shows it in the picker; no logout/login required.

## OIDC bootstrap semantics (slice 141, in design)

When OIDC callback receives `(idp_issuer, idp_subject)`:

1. **First-install detection.** `SELECT count(*) FROM tenants` == 0 → bootstrap path. Atomically (single transaction) create: (a) one tenant named "Default Tenant" (slice 144 lets the user rename it), (b) `super_admin` grant for this user (slice 142 owns the role surface), (c) `admin` role for this user in the new tenant, (d) `user_tenants` mapping row. `INSERT ... ON CONFLICT DO NOTHING` guards the unlikely two-concurrent-first-installers race.

2. **Established install, OIDC subject present in `user_tenants` for ≥1 tenant.** Normal login flow. If 1 tenant → auto-select. If ≥2 → show login picker (slice 141 AC).

3. **Established install, OIDC subject NOT in `user_tenants`.** Reject with HTTP 403 + page "You don't have access to security-atlas. Contact your administrator." Page renders the configured admin contact email if set in install config (slice 037 area). No auto-create: an OIDC sign-in never provisions a stranger. A tenant admin can instead invite a person with a one-time link and a local password (#3225, ADR 0029).

The slice-034 OIDC callback handler is the single owner of this branch. The slice-082 bootstrap-key admin path (local/dev provisioning before OIDC is wired) is complementary, not redundant — that path provisions the very first admin via API key when no OIDC IdP is configured at install time.

## `super_admin` role (slice 142, in design)

A GLOBAL role separate from per-tenant roles. NOT a member of the slice-018 per-tenant role enum.

- **`super_admins(idp_issuer, idp_subject, granted_at, granted_by)`** — NEW non-RLS table; granted to the `atlas_auth` role only (same pattern as `user_tenants`).
- **Capabilities:** create tenant (slice 143), rename tenant (slice 144 — though per-tenant admin can rename their own tenant too), demote another super_admin, view tenant inventory. Does NOT imply per-tenant admin/auditor/grc_engineer/viewer — to read/write inside Tenant A's GRC data, super_admin still needs an explicit `user_roles` grant in Tenant A.
- **Bootstrap (slice 141):** first OIDC sign-in on a fresh install atomically grants super_admin + admin-in-default-tenant in a single transaction.
- **Demotion safety rail:** a grant counts only on an account that can sign in, and the last such super_admin cannot be demoted, removed or deactivated over SCIM (self-demote included). Avoids the all-super_admins-leave deadlock.
- **Coordination with slice 141:** slice 141 reads `super_admins` (only the bootstrap-grant write) and stubs the table if 142 isn't merged first; slice 142 owns the full table + demotion-safety + read/write authz semantics.

## Switch-tenant wire format (slice 141, in design)

`POST /v1/me/current-tenant` with body `{tenant_id}` → 200 with `{current_tenant: {id, name, ...}, available_tenants: [...]}`.

- Server validates `tenant_id` is in the caller's `user_tenants` set; rejects 403 if not.
- Server updates `sessions.current_tenant_id` + writes one `session_tenant_switches` row inside a single transaction.
- 200 response shape lets the frontend update header chrome atomically — no extra round-trip.
- Frontend then invalidates TanStack Query cache + navigates the active page to its tenant-default landing (e.g. `/dashboard`) to avoid stale-data render on the new tenant.
- BFF at `web/app/api/me/current-tenant/route.ts` forwards bearer + atlas_session cookie per slice 110 pattern.
- No rate-limit at v1. No cross-tab BroadcastChannel at v1 (Tab A's next request will read the new tenant from session row; UI catches up on next navigation).

## Tenant-membership eviction (slice 141, in design)

User removed from `user_tenants[current_tenant_id]` while session active → next request hits R2 middleware in `internal/api/httpserver.go` (post-auth, pre-handler).

- **R2 check:** `if !userTenants.Contains(currentTenantID) → redirect("/login/tenant-picker?reason=membership-removed")`
- Cost: one indexed `user_tenants` lookup per tenant-aware request. ~0.5 ms.
- Picker page banner: "You were removed from [TenantName]. Choose another tenant or contact your administrator." If `user_tenants` empty → renders the slice-141 "Contact your administrator" page (same as Q3 established-install-unknown-user).
- **Super_admin specifically:** loss of per-tenant role in current tenant triggers R2 just like any user. Loss of super_admin status itself does NOT trigger R2 — only hides the "Create Tenant" affordance on the next request.
