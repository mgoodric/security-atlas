# Upgrading from v1.x to v2

This page is for an operator with a running v1.x install who is moving to
v2.0.0 or later. It lists what you must change, what the migrations do for
you, and every API contract change between the two releases.

It adds to [Upgrade](upgrade.md), which is the generic runbook (pin a
version, take a checkpoint, migrate, verify, roll back). Follow that runbook
for the mechanics; this page covers what is specific to v2.

Every claim names the code path or migration it was read from. Paths are
pinned to the `v2.0.0` tag. Nothing here was run against a live v2 server:
the claims come from reading the source, the migrations and the OpenAPI
diff, and anything not confirmed in code is marked **unverified**.

The `changelog.d/` files cited below that shipped by v2.1.0 are no longer on
`main`; read them in
[`changelog.d/` at the `v2.0.0` tag](https://github.com/mgoodric/security-atlas/tree/v2.0.0/changelog.d).

<!-- prettier-ignore-start -->
!!! note "Scope of the diff"
    The baseline is **v1.21.0**. If you run an earlier v1.x, migrations
    apply cumulatively, but the contract changes in v1.x releases before
    1.21.0 are in the [CHANGELOG](https://github.com/mgoodric/security-atlas/blob/main/CHANGELOG.md),
    not here. v2.0.0 to v2.1.x has no `BREAKING CHANGES` entry, so landing on
    the latest v2 adds no contract break beyond this page.
<!-- prettier-ignore-end -->

---

## In place or rebuild

**Upgrade in place.** That is the documented path ([Upgrade](upgrade.md)):
take a checkpoint, let `atlas-migrate` run (it runs first on every bring-up
and the server will not start until it succeeds), verify, and roll back by
restoring the checkpoint if needed.

- All 302 changed files under `migrations/sql` between v1.21.0 and v2.0.0
  are additions; none edits or deletes an earlier migration
  (`git diff --name-status v1.21.0 v2.0.0 -- migrations/sql`).
- No SCF migration is destructive. The destructive and data-rewriting
  migrations are listed [below](#migrations-that-rewrite-or-can-refuse-your-data).
- The repository does not say when a rebuild is justified. **Unverified
  inference:** rebuild only if you do not need continuity of the evidence
  ledger, owners and history, or if you altered an imported SCF catalog in
  place under an existing release label (see
  [Imported SCF anchors are frozen](#imported-scf-anchors-are-frozen)).
  Even then the fix is a new release label, not a rebuild.

Two things to do before you migrate:

1. Run the read-only scripts listed in
   [Run these before you migrate](#run-these-before-you-migrate). Four
   migrations abort on legacy data or on a role that cannot see every tenant;
   [`scripts/precheck-v2-aborting-migrations.sql`](https://github.com/mgoodric/security-atlas/blob/main/scripts/precheck-v2-aborting-migrations.sql)
   runs the data checks for three of them and reports the role check for the
   fourth. With that role row false, the upgrade most likely fails
   earlier, at `20260923000000_risk_categories` (its seed and back-fill
   run under FORCE RLS), with a less specific error (not run). The
   `dry-run-*`
   scripts size behavior changes and do not check the abort conditions.
2. Stop the old server before you migrate, and do not freeze an audit
   period between the migrate step and the new server coming up.
   `20261290000000_evidence_routed_kinds` records the instant it applied as
   a global cut-over. An audit period frozen (or a sample population
   created or frozen) **before** that instant keeps reading exactly the
   evidence it read before routing existed: control-free records of a
   routed kind are excluded (`routed.KindsAsOf` in
   [`internal/evidence/routed/routed.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/evidence/routed/routed.go)).
   `20261304000000_evidence_routing_kind_cutover` does the same per kind.
   Under Compose the risk is an **old binary running against the migrated
   schema**: a freeze it records lands after the cut-over but was made by
   code that predates routing. Migration `20261311000000` also makes an
   older binary's freeze fail (`audit period % is frozen without a recorded
control set`), so roll the binary and the schema together.

---

## SCF release pinning

v2.0.0 declares one breaking change in the catalog: every write that binds
an SCF code must name the SCF release the code comes from. There is no
fallback to "the current release"
([`changelog.d/1774.changed.md`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/changelog.d/1774.changed.md)).
v1.21.0 has no `scf_release` field on any write path (only the read-side
`?scf_release=` on coverage endpoints).

The release label is the `version` of the `scf` framework version
(`scfrelease.Lookup` in
[`internal/scfrelease/resolve.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/scfrelease/resolve.go)).
For the bundled sample and stock controls the label is `test-2026.3`
(v1.21.0's sample was `test-2026.1`). For your own catalog, use the
`release_version` it was loaded with by `atlas-cli catalog import-scf`.

### Adding `scf_release` to existing content

| Content                                             | What to add                                                                                                                                                                                                                                                                   | Read from                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| --------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Control bundle `control.yaml`                       | `scf_release: <label>` beside `scf_anchor_id`. Needed only when `scf_anchor_id` is a code; a UUID anchor needs none, and so does `anchor_fit: none` only when `scf_anchor_id` is empty (a code anchor with `anchor_fit: none` still needs it). Upload without it returns 400. | [`internal/control/manifest.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/control/manifest.go) (`MissingSCFRelease`), [`internal/control/store.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/control/store.go) (`bindSCFAnchor`)                                                                                                                                                              |
| Crosswalk                                           | Top-level `scf_release: "<label>"` in the YAML, or `atlas-cli catalog import-crosswalk --scf-release`. A `.xlsx` workbook takes it from its `SCF <release>` sheet; an OLIR STRM workbook names none, so the flag is required.                                                 | [`internal/api/soc2import/import.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/api/soc2import/import.go), [`cmd/atlas-cli/cmd_catalog.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/cmd/atlas-cli/cmd_catalog.go)                                                                                                                                                                                      |
| OSCAL catalog, profile, component-definition import | `atlas-oscal ... --scf-release <label>`, or an `scf-release` metadata prop. Checked before the bridge call, so a refusal writes nothing.                                                                                                                                      | [`internal/oscal/scfbind/scfbind.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/oscal/scfbind/scfbind.go), [`cmd/atlas-oscal/main.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/cmd/atlas-oscal/main.go)                                                                                                                                                                                                |
| Vendor-claim mapping                                | `PATCH /v1/oscal/component-claims/{id}/scf-anchor` body must carry `scf_release`, else 422.                                                                                                                                                                                   | [`internal/api/oscalcomponents/handler.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/api/oscalcomponents/handler.go)                                                                                                                                                                                                                                                                                                 |
| Mapping overlay edges                               | `scf_release` on `POST /v1/mapping-overlays`, as a CSV column on bulk import, and `--scf-release` on `atlas-cli mappings overlay add`. Missing: 400 `invalid_overlay_edge`. This feature is new in v2, so v1 has no overlay edges to convert.                                 | [`internal/mappingoverlay/store.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/mappingoverlay/store.go), [`internal/mappingoverlay/bulk.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/mappingoverlay/bulk.go), [`migrations/sql/20261029000000_fw_to_scf_overlay_edges.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/migrations/sql/20261029000000_fw_to_scf_overlay_edges.sql) |
| Stock policies                                      | `scf_release` in the policy frontmatter for `atlas-cli policy seed-stock`.                                                                                                                                                                                                    | [`internal/policy/seed/seed.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/policy/seed/seed.go)                                                                                                                                                                                                                                                                                                                       |

To find every control bundle that needs the line, run
`atlas-cli controls validate <dir>` (local, no network). It lists every
bundle missing `scf_release` in one run
([`cmd/atlas-cli/cmd_controls_validate.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/cmd/atlas-cli/cmd_controls_validate.go)).
The refusal on upload reads:
`control.yaml has scf_anchor_id but no scf_release; add one line naming the SCF release the code is from`.
An unknown label is a 404 (`unknown SCF release`), as is a code that is not
in that release.

To add the line to every such bundle in one run, use
`atlas-cli controls pin-scf-release <dir> --scf-release <label>`. It inserts
`scf_release: <label>` directly after `scf_anchor_id` and changes nothing else
in the file. It never overwrites an existing `scf_release` and never touches a
UUID anchor or an `anchor_fit: none` bundle (such a bundle with a code
`scf_anchor_id` is still refused by `validate` and upload until you remove the
anchor or add the release by hand). `--dry-run` lists what it would
change and writes nothing; a second run changes nothing. It edits files only
and uploads nothing. Read the warning below first.

<!-- prettier-ignore-start -->
!!! warning "Adding the pin to one of your own controls supersedes it"
    Only `description`, `external_refs` and `anchor_fit_note` change a
    control in place (`inPlaceManifestKeys` in
    [`internal/control/supersede.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/control/supersede.go)).
    The `scf_release` carve-out applies to shipped stock bytes only. So
    re-uploading a non-stock bundle with `scf_release` added mints a **new
    control id at version+1**. The audit log records that rows keyed on the
    old id (owners, evidence, evaluations, exceptions, risk links,
    walkthroughs) stay on the superseded row
    ([`docs/audit-log/1908-control-description-in-place-decisions.md`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/docs/audit-log/1908-control-description-in-place-decisions.md)).
    Run `atlas-cli controls carry-forward <old-control-id>` as a tenant
    admin after the upload to move the owner, exception, risk, decision,
    action-plan, change, incident and personnel-checklist links to the
    new version (`--dry-run` prints the per-table counts first). Evidence
    is an append-only ledger and does not move, nor do walkthroughs or
    checklist items; new evidence lands on the current version automatically
    (#1910) and history stays readable on the old version
    ([#3161](https://github.com/mgoodric/security-atlas/issues/3161),
    `docs/audit-log/3161-control-carry-forward-decisions.md`).
    Stored controls without `scf_release` keep working, because only
    upload enforces the field, so you do not have to retrofit pins until
    you next re-upload a bundle.
<!-- prettier-ignore-end -->

### What the migrations do about `scf_release`

**They do not back-fill stored controls, crosswalk edges or overlay edges,
and they do not need to.** Each of those is already tied to a specific SCF
anchor row, and every anchor belongs to exactly one release
(`framework_version_id NOT NULL` in
[`20260511000001_scf_anchors.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/migrations/sql/20260511000001_scf_anchors.sql)).
The release is implied by the anchor; only new writes must state it.

- [`20261028000000_component_claim_scf_release.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/migrations/sql/20261028000000_component_claim_scf_release.sql)
  adds a nullable `imported_component_claims.scf_release`. It does not
  back-fill: the file says the release a claim was bound in "is not knowable
  after the fact". **Manual:** vendor claims mapped before v2 keep
  `scf_release` NULL until you re-map them with the PATCH above. The column
  cannot fail on existing data.
- [`20261014000000_fw_to_scf_edges_crosswalk_source.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/migrations/sql/20261014000000_fw_to_scf_edges_crosswalk_source.sql)
  adds nullable `crosswalk_source` and `retired_at` with no back-fill.
  Pre-existing edges keep a NULL source: a YAML crosswalk import treats NULL
  as its own and can retire them if the file omits them; a workbook import
  never retires them (see "Bundled crosswalks converge on boot" in
  [Upgrade](upgrade.md)).
- The `scf_remap_proposals` migrations create new tables
  ([`20261119000000`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/migrations/sql/20261119000000_scf_remap_proposals.sql),
  [`20261128000000`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/migrations/sql/20261128000000_scf_remap_proposals_rebind_record.sql)
  and later). The back-fill `UPDATE` in `20261128000000` touches zero rows on
  an upgrade from v1.21.0.
- No SCF migration that fails on wrong-shape data was found. This is from
  searching for `scf_release`, `backfill` and SCF-related filenames, not from
  reading all 302 files.

### What happens on the first v2 boot

The bootstrap imports `test-2026.3` as the current release and `test-2026.1`
becomes legacy (`deploy/docker/bootstrap/bootstrap.sh`). Then:

1. Stock controls are re-pinned in place: a shipped stock manifest that adds
   `scf_release` where the stored one had none is in-place metadata, so the
   id, version, owners and evidence are kept ([`internal/control/supersede.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/control/supersede.go), `changelog.d/1773.changed.md`). **Five stock controls are the exception**
   because their evaluation query changed in v2: `soc2_cc6_6_boundary_protection`,
   `soc2_cc6_8_malware_protection`, `soc2_cc7_2_anomaly_detection` and
   `soc2_a1_1_capacity_monitoring` (`changelog.d/2920.fixed.md`,
   `changelog.d/2939.fixed.md`), and `soc2_cc1_4_competence_training`, whose
   `freshness_class` moved from `monthly` to `annual` (`changelog.d/2891.fixed.md`).
   On the first boot each is superseded by a new version. Owners, evidence,
   exceptions and risk links stay with the old version. Run
   `atlas-cli controls carry-forward <old-control-id>` as a tenant admin to
   move the links across (`--dry-run` first); evidence does not move, but new evidence lands on
   the current version automatically and history stays readable on the old one ([#3161](https://github.com/mgoodric/security-atlas/issues/3161)). Those changelog entries name no other superseded stock control; the
   list was not re-derived by diffing all 65 bundles (**unverified**).
2. Unpinned controls move to the current release's anchor only if the same
   code has the same title (`SameCodeAndTitle`). The rest stay on their old
   anchors, earn no framework credit, are logged as
   `control needs re-anchoring`, appear at
   `GET /v1/controls/needs-reanchoring`, and are queued in
   `GET /v1/controls/remap-proposals`. Decide each with
   `POST /v1/controls/remap-proposals/{id}/approve | approve-unchanged | keep-legacy | reject`.
   From 3.0.0 the two approve routes take a web sign-in: approve on
   `/controls/remap` (#3329). `approve-unchanged` also needs the
   `proposal_ids` to approve, at most 500 a call (#3437).
3. Crosswalk-edge remaps are at `GET /v1/admin/crosswalk-edge-remap-proposals`
   (super admin) and overlay-edge remaps at `/v1/mapping-overlays/remap-proposals`.
   Crosswalk-edge approvals restate each proposal's `content_digest`, and their
   `approve-unchanged` takes `proposals` (#3437).
4. Your own (non-stock) bundles are untouched at boot.

If you load your own catalog by setting `SCF_CATALOG`, v2 (#3061) also loads
the bundled sample with `import-scf --keep-current` so it stays legacy,
binds the stock content there, then re-imports your catalog to move stock
controls and edges across. `--keep-current` is one-way; only SQL can promote
a release again (`docs/SELF_HOSTING.md`). There is no new platform env var or
startup check for the release (`git grep -i scf v2.0.0 -- cmd/atlas`
returns nothing).

Stock-content changes also reach connectors: for example the AWS default
control moves from `scf:CRY-04` to `scf:CRY-07`, and the append-only
evidence ledger keeps the old codes. See the connector table in
[Upgrade](upgrade.md).

### Imported SCF anchors are frozen

[`20260916000000_scf_anchor_immutability.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/migrations/sql/20260916000000_scf_anchor_immutability.sql)
installs `enforce_scf_anchor_immutability()`. Once a release is imported
(status current, legacy or withdrawn), updating an anchor's `scf_id`,
`family`, `title`, `description`, `subtopics` or `framework_version_id` is
refused, even for `atlas_migrate`: _imported anchors are frozen — import the
changed catalog under a new release label_. A re-import under the same
label with different content fails with `ReleaseConflictError`
([`internal/api/scfimport/catalog.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/api/scfimport/catalog.go)).
The trigger does not scan existing rows.

---

## Run these before you migrate

Every script here is read-only (`BEGIN TRANSACTION READ ONLY`) and takes no flags. Run each as
the migrate/owner role, which bypasses RLS:

```bash
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f scripts/<script>.sql
```

Under `atlas_app` the counts see only the current tenant, or none, and read
low without saying so. The pre-check script reports whether your role
qualifies on its first row. Fetch the scripts from the v2.0.0 tag; the
pre-check is new in this guide and lives on `main`.

| Script                                                                                                                                                              | Tells you                                                                                                                                                                                                                                                             |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`scripts/precheck-v2-aborting-migrations.sql`](https://github.com/mgoodric/security-atlas/blob/main/scripts/precheck-v2-aborting-migrations.sql)                   | **Counts the data that makes three migrations abort** (checks 1 to 3 must be 0): cross-tenant sample evidence links, dangling group-mapping `idp_config_id`, non-canonical `user_roles.user_id`. Row 0 reports whether your role sees every tenant; it must be `true` |
| [`scripts/dry-run-2239-roles.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/dry-run-2239-roles.sql)                                           | Whose effective roles change once JWT sessions derive roles from `user_roles` (#2239), counted per tenant and role set                                                                                                                                                |
| [`scripts/dry-run-2450-vendor-owner-audit.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/dry-run-2450-vendor-owner-audit.sql)                 | Vendor owner changes that move from `me_audit_log` into `vendor_audit_log` (#2450)                                                                                                                                                                                    |
| [`scripts/dry-run-2401-roleless-users.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/dry-run-2401-roleless-users.sql)                         | Users with no `user_roles` row, who get 403 on every tenant route                                                                                                                                                                                                     |
| [`scripts/dry-run-2381-roles.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/dry-run-2381-roles.sql)                                           | Viewer and auditor sessions that lose evidence writes                                                                                                                                                                                                                 |
| [`scripts/dry-run-2402-key-roles.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/dry-run-2402-key-roles.sql)                                   | API keys whose label-derived role changes                                                                                                                                                                                                                             |
| [`scripts/dry-run-2431-bound-key-ceiling.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/dry-run-2431-bound-key-ceiling.sql)                   | User-bound keys (typically connector keys) that lose evidence push                                                                                                                                                                                                    |
| [`scripts/dry-run-2490-risk-score-numbers.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/dry-run-2490-risk-score-numbers.sql)                 | Stored risks whose score is not a JSON number                                                                                                                                                                                                                         |
| [`scripts/dry-run-2524-policy-audiences.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/dry-run-2524-policy-audiences.sql)                     | Policy audiences the migration rewrites to `everyone`                                                                                                                                                                                                                 |
| [`scripts/owner-link-dry-run.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/owner-link-dry-run.sql)                                           | Risk and vendor owners that will be linked to a user                                                                                                                                                                                                                  |
| [`scripts/dry-run-2240-overlay-requirement-tenant.sql`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/scripts/dry-run-2240-overlay-requirement-tenant.sql) | Cross-tenant overlay edges (the new guard checks new writes only)                                                                                                                                                                                                     |

---

## Migrations that rewrite or can refuse your data

`migrate.sh` applies each file with `psql --single-transaction`, so a failed
migration leaves no ledger row and the server does not start
([`deploy/docker/bootstrap/migrate.sh`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/deploy/docker/bootstrap/migrate.sh)).
Down migrations are never run automatically.

### Can abort on legacy data

Each pre-checks, deletes nothing and raises. Repair the data, then re-run.

| Migration                                     | Aborts when                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| --------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `20260808000000_sample_evidence_tenant_fk`    | `cross-tenant evidence links exist: sample_evidence=%, sample_annotations=%`                                                                                                                                                                                                                                                                                                                                                                            |
| `20261271000000_group_mapping_idp_config_fk`  | group-role mappings whose `idp_config_id` is missing or in another tenant                                                                                                                                                                                                                                                                                                                                                                               |
| `20261283000000_user_roles_canonical_user_id` | `user_roles` rows with a non-canonical uuid; fix per [`docs/runbooks/user-roles-canonical-user-id.md`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/docs/runbooks/user-roles-canonical-user-id.md)                                                                                                                                                                                                                                            |
| `20261125000000_drop_risk_category_enum`      | the migrate role is not a superuser or `BYPASSRLS` (check row 0 of the pre-check; with row 0 false the run most likely fails earlier, at `20260923000000_risk_categories`, with a less specific error, not run). Its data check, a risk whose `category_id` slug disagrees with its enum `category`, cannot fail on a v1.x database: `20260923000000_risk_categories` creates `category_id` and back-fills it from the enum earlier in the same upgrade |

### Rewrites existing rows

| Migration                                            | Effect                                                                                                                                                                                             |
| ---------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `20261125000000_drop_risk_category_enum`             | Drops `risks.category`, its trigger and the `risk_category` type. The down migration is lossy (custom slugs become `operational`). SQL readers must join `org_risk_categories`.                    |
| `20260809000001_risk_acceptance_status`              | Sets `acceptance_status='approved'` on every risk with `treatment='accept'`. New risks default to treatment `untreated`, not `avoid`.                                                              |
| `20261015000000_risk_review_cadence`                 | Back-fills `risks.review_due_at` (created_at plus the tenant cadence, default 365 days). The down migration does not undo it.                                                                      |
| `20261130000000_module_switches`                     | Renames flag `oscal.export` to `vendor.claims`; resets stored-`false` switches for `risk`, `vendor`, `policy`, `exceptions` to `true`, because the switches are now enforced.                      |
| `20261273000000_policy_audience_generic_to_everyone` | Rewrites `employee`, `all`, `all_staff`, `contractor` to `everyone` in `acknowledgment_required_roles`; other values are left and flagged in the UI.                                               |
| `20261021000000_normalize_user_principal_ids`        | Deletes prefixed duplicate `auditor_assignments` rows; strips `user:` from `auditor_assignments.user_id` and `notifications.recipient_user_id`.                                                    |
| `20261226000000_risk_vendor_owner_users`             | Links `risks.owner_user_id` and `vendors.owner_user_id` on an exact name or email match to one active user; free text is kept.                                                                     |
| `20260811000000_oauth_client_tenant_binding`         | On a single-tenant install, binds **every** unbound OAuth client to that tenant, including public clients you left unbound on purpose. See [Migrating from API keys to OAuth](migration/oauth.md). |
| `20260810000000_single_tenant_bootstrap_super_admin` | Grants `super_admin` to the oldest active admin if `super_admins` is empty and there is exactly one tenant.                                                                                        |
| `20261031000000_self_approval`                       | Back-fills `framework_scopes.submitted_by`; a row left NULL must be re-submitted before it can be approved. `tenants.allow_self_approval` defaults off.                                            |
| `20261258000000`, `20261309000000`                   | Back-fill `framework_scopes.activated_at` and `exceptions.activated_at`/`expired_at`, using stand-in dates where the audit log has none.                                                           |
| `20261311000000_audit_period_frozen_controls`        | Back-fills the frozen control set of already-frozen periods from the **current** catalog (weaker verification for those periods).                                                                  |

### New constraints on writes

After the upgrade these refuse new writes; existing rows are unaffected.
Frozen audit periods cannot be changed, deleted or truncated
(`20261307000000`, `20261313000000`, `20261316000000`); test teardown by
`TRUNCATE` on those tables now fails. Activated framework-scope revisions
are frozen (`20261103000000`). Several audit tables are append-only. Run the
binary and the schema from the same release: an older binary freezing a
period raises `audit period % is frozen without a recorded control set`.

**Postgres.** The bundled `postgres` service stays `postgres:16-alpine`.
Migration `20261226000000` uses `ON DELETE SET NULL (col)` (PG15+) and
`migrate.sh` uses psql `\getenv` (psql 15+), so the effective minimum is
PostgreSQL 15 even though `CONTRIBUTING.md` says 16+.

---

## Authorization changes

### Free-text role labels derive nothing (breaking, #2596)

For an **unbound API key, a `client_credentials` token or a legacy
credential**, the `owner_roles` label is the grant. In v1.21.0 **any
non-empty label became `control_owner`**, with no viewer or auditor exception
(`case len(cred.OwnerRoles) > 0` in `derivedRolesFor`,
[`internal/authz/input.go:135` at v1.21.0](https://github.com/mgoodric/security-atlas/blob/v1.21.0/internal/authz/input.go#L135)). In
v2 only the canonical names `admin`, `grc_engineer`, `control_owner`,
`auditor` and `viewer` count, and free text is dropped
(`labelRoles` and `derivedRolesFor` in
[`internal/authz/input.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/authz/input.go);
`roleLabelIsGrant` in
[`internal/authz/roles.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/authz/roles.go);
decision log
[`2596`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/docs/audit-log/2596-free-text-labels-derive-nothing-decisions.md)).

| Credential                                 | v1.21.0            | v2.0.0                                       |
| ------------------------------------------ | ------------------ | -------------------------------------------- |
| Unbound key or token, free-text label only | `control_owner`    | no role; the normal 403                      |
| Same, free text plus a canonical name      | `control_owner`    | only the canonical part                      |
| Same, label `grc_engineer` or `admin`      | `control_owner`    | `grc_engineer` or `admin` (widens)           |
| Unbound key, label `viewer` or `auditor`   | `control_owner`    | only `viewer` or `auditor` (narrows)         |
| No label at all                            | `grc_engineer`     | `grc_engineer` (kept for connector push)     |
| Key bound to a user                        | owner's live roles | label is a ceiling on the owner's live roles |

There is **no SQL migration and no dry-run script** for this change. To fix a
credential, mint a replacement with a canonical role through
`POST /v1/admin/credentials` and `owner_roles: ["control_owner"]` (or
whichever role it needs). In v2.0.0 and v2.1.0 `owner_roles` is settable only on the HTTP route
([`internal/api/admincreds/http.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/api/admincreds/http.go)),
so `atlas-cli credentials issue` yields a bare key in those releases. Releases after
v2.1.0 add `atlas-cli credentials issue --owner-roles control_owner`
([#3162](https://github.com/mgoodric/security-atlas/issues/3162),
[#3164](https://github.com/mgoodric/security-atlas/pull/3164)): it takes one or
more of the five canonical roles, comma-separated or repeated, and sets them at
issue time. The flag does not combine with `--reset-bootstrap`; see
[`cli.md`](cli.md#credentials). The CLI route needs an admin credential
(`IsAdmin`); a tenant admin by role holds none, so they use the HTTP route.
Both paths apply the same mint guard: a tenant admin cannot
mint an `is_admin` or `is_approver` key, and must hold every role it
labels. The exact 403 body for a denied route was not traced (**unverified**).

### User sessions and bound keys (also v2.0.0)

- JWT sessions derive roles from live `user_roles` only; the role claim in
  the token is ignored, and a revocation applies on the next request (#2496, `changelog.d/2496.security.md`).
- A user with **no `user_roles` row gets 403 on every tenant route**; in
  v1.21.0 they acted as `grc_engineer` (#2401, `changelog.d/2401.security.md`). Run the roleless-users dry
  run first.
- Viewer and auditor sessions and keys cannot write evidence, artifacts or
  walkthroughs (#2381, #2402; `changelog.d/2381.security.md`, `changelog.d/2402.security.md`).
- A key bound to a user holds the intersection of its label and the owner's
  live roles. An unlabelled bound key holds only the owner's live roles, so
  connector keys minted by a non-`grc_engineer` owner lose evidence push
  (#2431, `changelog.d/2431.security.md`). Fix by minting an unbound key or granting the owner
  `grc_engineer`.
- `DELETE /v1/risks/{id}` is admin-only (403 otherwise); use close and
  reopen
  ([`internal/api/risks/handlers.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/api/risks/handlers.go)).
- gRPC `AdminCredentialsService` needs a tenant admin (#2167). Global catalog writes
  and the demo seed need `super_admin` (#1833, #1872; `ResetBootstrap` in
  [`internal/api/install_reset.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/api/install_reset.go)). A key cannot mint a key wider than
  itself (403, #2656, `changelog.d/2656.security.md`). The last two are from changelog
  fragments and commit subjects; the handlers were not re-read (**unverified**).
- Widening, not breaking: org admins reach their own tenant's users, SSO,
  SCIM, group mappings, features, API keys and audit log (`changelog.d/2503.changed.md` and
  `2503-2` to `2503-6`); viewers read the risk register (`changelog.d/2556.fixed.md`).

IdP group mappings are not changed by #2596: they write canonical roles into
`user_roles`. Migration `20261271000000` can abort on dangling mappings (see
above), and `POST /v1/admin/group-role-mappings` now refuses a non-canonical
role with 400.

---

## API contract changes, v1.21.0 to v2.0.0

### How this list was produced

```bash
git show v1.21.0:docs/openapi.yaml > old.yaml
git show v2.0.0:docs/openapi.yaml  > new.yaml
go install github.com/oasdiff/oasdiff@latest       # 1.42.0 when run
oasdiff summary   old.yaml new.yaml
oasdiff breaking  old.yaml new.yaml --format text
oasdiff changelog old.yaml new.yaml --format text
# proto: extract each tag's proto/ tree, then compare. buf's default FILE
# rules apply, which match this repo's.
mkdir -p old-proto new-proto
git archive v1.21.0 proto | tar -x -C old-proto
git archive v2.0.0  proto | tar -x -C new-proto
(cd new-proto/proto && buf breaking . --against ../../old-proto/proto)
```

`oasdiff` was checked first against a fixture pair with six known breaking
changes and flagged all six. Result for the real pair: 110 endpoints added,
2 removed, 31 modified, 12 schemas added; `breaking` reports 5 errors and 1
warning. `buf breaking` exits 0 with no findings (the same command in the reverse direction exits 100 and lists the removed rpc and fields, so the check can fail).

**The OpenAPI spec cannot show most breaking changes.** At v2.0.0
`docs/openapi.yaml` has 413 operations but one `requestBody`, and most
responses are the generic `Ack`. So the sections on rejected requests,
response shape and authorization below come from the 538 fragments in
`changelog.d/` at v2.0.0 plus the handler code, and items are marked
"changelog only" where the status code was not re-read in a handler. Hidden
(`x-internal: true`) operations are in the oasdiff counts, since clients can
still call them.

### Removed or replaced

| Change                                                                                                                                                                                                       | Use instead                                      |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------ |
| `GET /v1/features/enabled` removed (`changelog.d/2339-2.removed.md`)                                                                                                                                         | `GET /v1/me/modules`                             |
| `GET /v1/upcoming` removed (`changelog.d/2130.changed.md`)                                                                                                                                                   | `GET /v1/calendar?from=&to=`                     |
| Feature key `oscal.export` renamed `vendor.claims`; SSP and POA&M export is feature `audit.oscal_export` (default on); `/v1/me/modules` nests vendor claims under `features` (`changelog.d/2171.changed.md`) | the new keys                                     |
| `PATCH /v1/action-plans/{id}` with `status: "verified"` returns 422 (`internal/api/actionplans/handlers.go`, `changelog.d/2108.added.md`)                                                                    | `POST /v1/action-plans/{id}/verify`              |
| `PATCH /v1/framework-scopes/{id}` on an activated or superseded scope returns 409 (`ErrPredicateFrozen` in `internal/frameworkscope/store.go`, `changelog.d/1965.changed.md`)                                | `POST /v1/framework-scopes` with `from_scope_id` |
| `risks.category` column dropped (SQL only; the API still accepts the old enum values as slugs; `changelog.d/1819.changed.md`, migration `20261125000000_drop_risk_category_enum`)                            | join `org_risk_categories`                       |

### Requests that were valid and are now rejected

**Risk scores (U39).** On `POST /v1/risks` and `PATCH /v1/risks/{id}`, a
score field that is not a bare JSON number in range is refused. There are
two statuses in v2.0.0, not one
([`internal/risk/score_write.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/risk/score_write.go),
[`internal/api/risks/handlers.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/api/risks/handlers.go)):

The methodology schema runs first, then the number check
(`PrepareCreateScores` on create in `score_write.go`; `record.go` lines 142 and 147 on PATCH, which validates the inherent score only and never writes `residual_score`). Which status you get depends on the methodology and the field:

- **400** `risk: inherent_score failed methodology schema: ...` (`ErrInherentScoreInvalid`, `methodology.go`). For `nist_800_30` and `qualitative_5x5` the schema requires `likelihood` and `impact` as integers from 1 to 5, so a quoted `"3"`, a missing field, `3.5` or `9` is a 400. The exact string was not run (**unverified**).
- **422** `risk: score field must be a JSON number in range: inherent_score.severity must be a JSON number, got a string` (`ErrScoreNotNumeric`). It covers `score` and `severity` (0 to 25) on every non-FAIR methodology, since the nist and qualitative schemas do not constrain them, and `likelihood` and `impact` on `cis_ram` and `iso_27005`, whose schema only requires a non-empty object. It also covers a residual score without `score`, `severity` or `likelihood` plus `impact`.
- **400** `residual_score requires an inherent_score` on create.
- The same rule applies to MCP `create_risk` (#2502). Omitting `inherent_score` creates an unscored risk instead of an error (`changelog.d/2511.added.md`).
- Stored string scores are not rewritten; every reader treats them as unscored. Count them with the 2490 dry run (`scripts/dry-run-2490-risk-score-numbers.sql`; `changelog.d/2490.changed.md`).

**Other rejections** (status confirmed in code at v2.0.0 unless marked):

- `POST /v1/risks` with `acceptance_status=approved`, `accepter` or `accepted_until`: 400 `treatment_validation_failed` (`internal/api/risks/handlers.go`). Proposing an acceptance needs `justification` and `proposed_until` (400), and 403 for a credential bound to no user (`changelog.d/2391.changed.md`, `changelog.d/2623.security.md`).
- `PATCH /v1/risks/{id}`: unknown JSON fields 400 (`DisallowUnknownFields`); a weak `If-Match` 400, a stale one 412, a body over 1 MiB 413, no credential 401; treatment and acceptance fields 400. `If-Match` is optional, so old clients keep last-write-wins (`decodePatch` and the ETag checks in `internal/api/risks/handlers.go`). `external_ref` duplicates: 409 `external_ref_taken` (migration `20261278000000_risks_external_ref`).
- `GET /v1/risks`: `review_due_from` after `review_due_to` 400; `severity_band` other than `high|medium|low` 400 (`internal/api/risks/saved_view.go`; the band check is from `changelog.d/2132.changed.md`, **unverified** in code).
- SCF release missing: see [above](#adding-scf_release-to-existing-content).
- `POST /v1/exceptions`: invalid `scope_cell_predicate` 400; body over 1 MiB 413; approve, deny, activate, revoke by an unbound key or client 403 (`internal/api/exceptions/handlers.go`, `changelog.d/2343.security.md`, `changelog.d/2101.changed.md`).
- Approvals of policies, framework scopes and exceptions: the approver cannot be the requester unless the tenant sets `allow_self_approval` (403); machine credentials never approve (`changelog.d/2101.changed.md`, `changelog.d/2446.security.md`, `changelog.d/2459.security.md`). Publishing a policy needs a live linked control (422, `ErrNoLiveLinkedControl`). Synced policies (`source_attribution: "synced"`) refuse edit, submit, approve and publish with 409 (`changelog.d/2852.added.md`, changelog only).
- Evidence push of kind `policy.acknowledgment.v1`: 403 `scope_violation` (`ErrOwnedKind` in `internal/evidence/ingest/ingest.go`, `changelog.d/2873.security.md`). A write that loses to a concurrent audit-period freeze: 409 `concurrent_freeze`, was 500 (`changelog.d/3060.fixed.md`, changelog only).
- `POST /v1/samples/{id}/annotations` with an evidence record the sample did not draw: 400 (`changelog.d/2425.security.md`). Questionnaire answer citations must resolve in the tenant, else 400 (`changelog.d/2653.security.md`).
- `POST /v1/framework-scopes/{id}/activate` with `effective_from` not after the latest frozen audit-period freeze: 409 (`ErrEffectiveBeforeFreeze` in `internal/frameworkscope/store.go`, `changelog.d/2078.fixed.md`).
- `GET /v1/controls?include=state&freshness=` with a value other than `fresh|stale|no_evidence`: 400 (`internal/api/controls/list.go`).
- `POST /v1/controls/{id}/evaluate`: 6 per minute per principal per replica, then 429 with `Retry-After` (`ATLAS_EVALUATE_RATE_PER_MIN`, `changelog.d/2479.added.md`).
- PDF exports: one person or tenant runs at most all but one of the render slots (at least one; docker compose sets the tenant share to 2) and has a bounded number waiting; over that, 503 with `Retry-After` (`ATLAS_PDF_RENDER_MAX_PER_TENANT` and siblings, `changelog.d/3271.added.md`).
- Aggregation-rule and overlay writes with no credential id: 401 `credential missing`; they were recorded as actor `system` (`changelog.d/2375.fixed.md`).
- Admin: removing the last tenant admin refused; `super_admin` as a mapped role 400; `POST /v1/admin/credentials` accepts new `purpose: "policy-sync"`, and such keys are refused on every other route (`changelog.d/2849.added.md`, `changelog.d/2503-4.changed.md`, `changelog.d/2643.fixed.md`).
- `POST /v1/admin/install/reset-bootstrap`: the required client-supplied `token` is dropped; the server mints the recovery key and returns it. Needs `super_admin` (an admin credential suffices only on a single-tenant install). `oasdiff` flags a "required body added"; the endpoint already existed, so that is an artifact ([`internal/api/install_reset.go`](https://github.com/mgoodric/security-atlas/blob/v2.0.0/internal/api/install_reset.go)).
- Sign-in with an unusable saved IdP config returns a generic 503. An IdP issuer in a private address range is refused unless `ATLAS_OIDC_ALLOW_PRIVATE_ISSUERS=true`. Webhook and Slack delivery to a receiver that redirects (3xx) fails (`changelog.d/2534.security.md` and `internal/auth/oidc/oidc.go` for the private-issuer opt-in; `changelog.d/2609-3.security.md`, `changelog.d/2034.security.md`, `changelog.d/2304.security.md` for the rest; changelog only).

### Response changes

- `GET /v1/search`: required `groups` array, new `policies` hit type, hits ordered by group (controls, risks, policies, evidence, anchors) and `limit` shared across groups. A client with an exhaustive switch on hit `type` breaks. These are the `oasdiff breaking` errors, plus a warning that the `types` query parameter pattern was widened to accept `policies` (old values still pass; `changelog.d/2067.changed.md`).
- A switched-off feature answers **409 `feature_not_enabled`**, not 503. A switched-off module answers 404; an unreadable switch answers 503 `module_state_unavailable` with `Retry-After` (`internal/api/httpresp/httpresp.go`, `changelog.d/2339.security.md`, `changelog.d/2352.security.md`). Risk, Policies, Questionnaires, Personnel, Exceptions and Third-party risk can be switched off.
- Dashboard export `upcoming.category` values changed from `exception, policy_ack, vendor_review, vendor_renewal, audit_period` to `audit, exception, policy, vendor, control, risk, action_plan, policy_ack, offboarding` (`changelog.d/2130-2.changed.md`).
- `GET /v1/risks` defaults to `status=open`, hides roll-up risks unless `?include_rollups=true`, and caps pages at 500. Board pack and brief treatment strings read `accept (approved)` or `accept (proposed)`, and new risks default to treatment `untreated`, not `avoid` (`changelog.d/2132.changed.md`, `changelog.d/1746.changed.md`; omitted `inherent_score` is accepted, `changelog.d/2511.added.md`).
- `GET /v1/controls/remap-proposals` is paged (`limit` 100, max 500, `cursor`). `GET /v1/anchors` reports `scf_release` (`changelog.d/2325.changed.md`, `internal/api/anchors/handlers.go`).
- Stock content changed: SCF codes of stock controls and 70+ sample rows were remapped, 45 SOC 2 control descriptions rewritten, SOC 2 `requirement_count` went from 43 to 61, and five stock controls were superseded on boot (see [first v2 boot](#what-happens-on-the-first-v2-boot)), so their ids change and owners must be re-assigned.
- Control results can change on upgrade: evidence queries now see only the control's declared `evidence_kind` (commit a0d4cf391; the `evidence.proto` comment for routed kinds, #2924).

### Proto and gRPC

All proto changes are additive (`buf breaking` reports none, and the diff was also read by hand): rpc `ResetBootstrap`,
`EvidenceReceipt.linked_control_id`, and the new OSCAL fields `demo`,
`excluded_requirements`, `excepted_cells`, `demo_evidence_ids` and
`evaluated_as_of`. Nothing is removed, renumbered or retyped. The gRPC
behavior changes are the authorization changes above.

---

## Configuration and deployment

No environment variable was removed or renamed (a diff of the quoted
`UPPER_SNAKE` literals in non-test Go, plus `.env.example` and compose).
That diff does not cover names built at run time, the web app or
connectors. Added settings that can change boot behavior:

| Setting                                          | Effect                                                                                                                                                                                                                                                                                                                                            |
| ------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ATLAS_OIDC_SECRET_KEY` or `_FILE`               | Base64 of 32 bytes, sealing IdP client secrets. Unset is not a boot error, but saved SSO config cannot store a secret. Set but malformed stops boot. Secrets saved in plaintext before v2 are refused at sign-in until re-entered. Read from `internal/auth/idpconfig/secret.go`; `changelog.d/2034.security.md`, `changelog.d/2609.security.md`. |
| `ARTIFACTS_BUCKET`                               | v1.21.0 had no artifact store. If you set it and the bucket is unreachable, atlas exits at boot. Compose now waits for `minio-mc` to finish. Read from `buildArtifactStore` in `cmd/atlas/main.go` and `deploy/docker/docker-compose.yml`.                                                                                                        |
| `ATLAS_ALLOW_MULTI_TENANT`                       | Exactly `true` lets a super admin create a second tenant. Unset refuses it. Existing multi-tenant installs are unaffected. Read from `internal/api/admintenants/handler.go` (ADR 0023).                                                                                                                                                           |
| `TRUSTED_PROXY_CIDRS`                            | Compose default changed from empty to web's `/32` on the new `bffnet`. If you set your own, keep web's `/32` in the list. Read from `deploy/docker/docker-compose.yml`.                                                                                                                                                                           |
| `ATLAS_BFF_SUBNET`, `WEB_BFF_IP`, `ATLAS_BFF_IP` | New private network `10.125.0.0/29`; a host network overlapping it fails `docker compose up`. Set all three together to move it. Read from `deploy/docker/docker-compose.yml`.                                                                                                                                                                    |

The `minio` and `minio-mc` images moved from `minio/*:latest` to a pinned
Chainguard image; whether it reads an existing `minio-data` volume
identically is **unverified**. The bootstrap image's psql base moved to a
newer Alpine tag. `atlas-cli` gains `--allow-insecure-http` and refuses
plain `http://` to a non-loopback host without it; `--insecure` (gRPC) is
loopback-only; `oauth issue-client` now binds a client to a tenant. Session
cookie, JWT cookie and claim names are unchanged; in-flight OIDC logins fail
across the upgrade.

---

## Checklist

1. Take the checkpoint ([Upgrade](upgrade.md), step 2).
2. Run `precheck-v2-aborting-migrations.sql` and repair every non-zero count, then run the `dry-run-*` scripts to size the behavior changes.
3. Re-mint unbound API keys and machine credentials whose `owner_roles` is free text.
4. Assign a role to every user with none.
5. Add `scf_release` to control bundles, crosswalks and importers before the next upload (`atlas-cli controls validate`).
6. Change clients that send string risk scores, call the two removed endpoints, or switch on search hit `type`.
7. Migrate, then work the re-anchoring and remap queues and re-map vendor claims.
