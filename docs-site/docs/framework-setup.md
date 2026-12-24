# Framework setup — SCF + SOC 2

<!-- Slice 057 shipped the control-detail screenshot at
     docs/images/control-detail.png. Kept out of the docs-site to
     avoid duplicating ~250 KB; the canonical render is in the README
     "Screenshots" section. -->

<!-- prettier-ignore-start -->
!!! info "What you'll learn"

    - Why every framework maps through SCF anchors
    - How the SOC 2 v2017 crosswalk is loaded
    - How to read a `requirement → anchor → controls` traversal
<!-- prettier-ignore-end -->

## Why SCF is the spine

security-atlas does **not** duplicate controls per framework. Instead,
every framework's requirements map to **SCF anchors** via NIST IR 8477
STRM-typed edges. One control authored against an SCF anchor satisfies
every framework requirement whose mapping points at the same anchor.

This is constitutional invariant #1: **one control, N framework
satisfactions** — never `requirement → requirement` directly.

| Concept                   | What it is                                                                            |
| ------------------------- | ------------------------------------------------------------------------------------- |
| **SCF anchor**            | A spine control identifier (~1,400 in the SCF catalog) — the canonical control unit   |
| **STRM edge**             | A typed mapping between a framework requirement and an SCF anchor (e.g., `subset_of`) |
| **Framework requirement** | A row in a `framework_version` (e.g., SOC 2 v2017 `CC6.1`)                            |
| **Control**               | A tenant-authored implementation anchored to an SCF anchor                            |

## Step 1 — the SCF catalog is already seeded

The `atlas-bootstrap` container imported the SCF catalog on first boot
(see [Install](install.md#whats-seeded-for-you)). You can confirm:

```sh
curl -fsS http://localhost:8080/v1/anchors \
  -H "Authorization: Bearer $ATLAS_TOKEN" | jq '.anchors[0]'
```

You should see a JSON anchor row with `scf_id`, `family`, `name` and
`description`. If the response is empty, re-run bootstrap:

```sh
docker compose -f deploy/docker/docker-compose.yml \
  run --rm atlas-bootstrap
```

## Step 2 — load SOC 2 v2017

The SOC 2 framework version and its STRM crosswalk ship as a YAML
crosswalk at `data/crosswalks/soc2-tsc-2017.yaml`. The bootstrap
container loads it automatically; on a clean re-import, point
`DATABASE_URL` at the `atlas_migrate` role and run:

```sh
just import-soc2 data/crosswalks/soc2-tsc-2017.yaml

# equivalently, without `just`:
security-atlas-cli catalog import-crosswalk data/crosswalks/soc2-tsc-2017.yaml
```

The import is idempotent — re-running the same file is a no-op.

Confirm the framework is registered:

```sh
curl -fsS http://localhost:8080/v1/frameworks \
  -H "Authorization: Bearer $ATLAS_TOKEN"
# { "frameworks": [ { "slug": "soc2", "name": "SOC 2 (System and Organization Controls 2)", "issuer": "AICPA", ... } ] }
```

The import registers framework version `2017` with 61 requirements: the
Common Criteria (CC1.1-CC9.2) plus the Availability, Confidentiality,
Processing Integrity and Privacy criteria. A requirement's natural key is
`soc2:2017:<code>`, e.g. `soc2:2017:CC6.1`.

## Step 3 — inspect a crosswalk

Pick a SOC 2 requirement and traverse to its SCF anchors + your tenant's
controls:

```sh
curl -fsS http://localhost:8080/v1/requirements/soc2:2017:CC6.1/coverage \
  -H "Authorization: Bearer $ATLAS_TOKEN" | jq
```

A shape you should see:

```json
{
  "requirement": { "id": "...", "code": "CC6.1", "title": "Logical access controls", ... },
  "anchors": [
    {
      "scf_id": "IAC-01",
      "name": "Identification & Authentication Policy",
      "relationship_type": "subset_of",
      "strength": 0.9,
      "origin": "catalog",
      ...
    }
  ],
  "controls": [
    {
      "id": "...",
      "bundle_id": "soc2_cc6_1_logical_access_baseline",
      "scf_id": "IAC-01",
      "title": "Identity provider requires phishing-resistant MFA for everyone",
      ...
    }
  ],
  ...
}
```

Read this as: **CC6.1** is a subset of **IAC-01**; your tenant has one
control anchored to IAC-01; therefore CC6.1 is satisfied through that
control. No CC6.1-specific control was ever needed.

## What "no relationship" means

STRM stores "confirmed no overlap" as data. The coverage endpoint
filters those edges out by design — they surface only in the
mapping-inspector UI, not the coverage view.

## Controls not mapped yet

If nobody has decided which SCF control fits, don't pick a poor match and
don't claim that none fits. Record the control as **Not mapped yet**
(`anchor_fit: not_mapped_yet`): it has no `scf_anchor_id` and needs no
note.

| State          | Shown as       | Meaning                                                                |
| -------------- | -------------- | ---------------------------------------------------------------------- |
| not_mapped_yet | Not mapped yet | Nobody has decided. There is work to do.                               |
| none           | No SCF fit     | Someone decided that no SCF control fits, and wrote a note saying why. |

The control keeps your control ID and tested-under criteria, takes
evidence, is evaluated and can be linked to risks. It earns no framework
credit until it is mapped. In a control import, choose **Approve as not
mapped yet** on the row. A named
person has to approve it, and **Approve clear rows** never chooses it.
Approving a row with an anchor instead asks for its fit, as below.

**Controls → Not mapped yet** lists every control left to map, with how many
there are. For each one, either:

- pick an SCF anchor, from suggestions (the same crosswalk and keyword
  suggestions a control import gives, each showing how many of the control's
  tested-under criteria it reaches) or from a search of the catalog, then say
  how well it fits: **exact**, or **partial** with a note saying what the
  anchor misses. Neither is preselected; or
- confirm that no SCF control fits, with a note. The control becomes
  `anchor_fit: none`.

Either choice needs a named person with the admin, GRC engineer or approver
role, creates a new version of the control, as any change of fit does, and
writes a **Control mapping** row in the activity log. The anchor has to come
from the current SCF release: if a newer one was imported while the page was
open, reload and pick again. The control's **History** tab lists each version,
who made it and when, and each fit note with its author, and links to earlier
versions, where their evidence stays. The downloaded bundle carries the
choice. "Audited under" links an unanchored control to the same page,
including one already confirmed as `none` that you now want to anchor, whose
note is shown first.

Owner, risk and exception links stay on the old version until a tenant
admin moves them with `POST /v1/controls/{id}/carry-forward`, where `{id}`
is the **old** control's ID. Existing evidence and evaluations stay on the
old version. See
[Carry a superseded control's links to its successor](cli.md#carry-a-superseded-controls-links-to-its-successor).

A bundle declares the state like this:

```yaml
bundle_schema_version: "1"
bundle_id: ac-07
title: "Annual ethics lunch"
anchor_fit: not_mapped_yet
implementation_type: manual_attested
```

## Controls with no SCF equivalent

Some controls an auditor tests have no real SCF equivalent. SOC 2 CC1
is the common case: audit committee existence, independence and
meeting cadence; recruitment and retention; performance reviews. SCF
has nearby governance and HR controls (GOV-09, HRS-02), but they cover
these only loosely.

Don't make up a closer mapping and don't drop the control. Record how
well the anchor fits in the control's `control.yaml`:

| `anchor_fit` | Meaning                                                                                 |
| ------------ | --------------------------------------------------------------------------------------- |
| `exact`      | The SCF anchor covers the control. This is the default when `anchor_fit` is omitted.    |
| `partial`    | The anchor covers the control's intent only in part.                                    |
| `none`       | No SCF control fits. The anchor is the nearest catch-all, or the control has no anchor. |

`anchor_fit_note` is required when `anchor_fit` is `partial` or `none`.
Use it to say what the anchor misses, so an auditor reading the control
sees the gap without asking.

Recommended handling:

1. Anchor the control to the nearest SCF control, or leave
   `scf_anchor_id` out if nothing is close.
2. Set `anchor_fit: none` and write an `anchor_fit_note`.
3. Expect framework credit only through the anchor. An anchored control
   satisfies whatever requirements map to its anchor; an unanchored
   control satisfies none. For an anchored control, a tenant overlay
   edge maps a requirement its anchor misses to that anchor for your
   organisation, and coverage counts it. Add one with **Add overlay edge**
   on the audited-under page, or load many from a CSV or YAML file on the
   framework's version page. Both take a web sign-in (#3329).
   `atlas-cli mappings overlay export` writes them back out as CSV.

```yaml
bundle_schema_version: "1"
bundle_id: soc2_cc1_2_audit_committee_independence
title: "Audit committee independence"
scf_anchor_id: GOV-09
anchor_fit: none
anchor_fit_note: >-
  SCF has no control for audit committee independence. GOV-09 is the
  nearest governance catch-all; the evidence is the committee charter
  and the annual independence attestation.
implementation_type: manual_attested
```

A control with no anchor at all:

```yaml
bundle_schema_version: "1"
bundle_id: soc2_cc1_4_recruitment_retention
title: "Recruitment and retention"
anchor_fit: none
anchor_fit_note: >-
  No SCF control covers recruitment and retention practices.
implementation_type: manual_periodic
```

`atlas-cli controls validate` and the upload reject an unknown
`anchor_fit` value and a `partial` or `none` fit with no note. A missing
`scf_anchor_id` is still rejected unless `anchor_fit` is `none` or
`not_mapped_yet`, and `not_mapped_yet` with an `scf_anchor_id` is rejected.

The fit shows on the control detail page, controls with a fit other than
`exact` carry a marker in the controls list, and the list's
**Anchor fit** filter narrows to them. The controls export
(`GET /v1/controls/export`) carries `anchor_fit` and `anchor_fit_note`
columns, and `GET /v1/controls?include=state&anchor_fit=none` filters
the API list.

## Add your own framework

An admin or GRC engineer can add a framework that isn't bundled, such as a
customer's security schedule or an internal standard. Only your
organisation sees it. SCF stays the hub: this adds a framework beside
SOC 2 and ISO 27001, and its requirements need no SCF mapping.

1. Prepare a CSV or XLSX file with one requirement per row: a code, a
   title and, optionally, a description. Only the first sheet of a
   workbook is read. Formulas are not evaluated; the value saved in the
   file is used.
2. Open **Frameworks** and choose **Add framework**. Give the framework a
   name and a version, choose the file and select **Preview**.
3. Check the columns. Common headers such as `Code`, `Requirement ID`,
   `Title`, `Name` and `Description` are recognised. Choose any other by
   hand. If a column was wrongly taken as the description, choose **None**.
4. Read the preview. Every row is accepted or rejected with the reason: no
   code, no title, a code already used on an earlier row, text that is too
   long or not UTF-8, or a row above the header row. Blank rows are
   counted. Nothing is saved yet.
5. Confirm. The accepted rows are saved and each requirement reads **Not
   mapped**. The addition is written to the audit log.

| Limit       | Value             |
| ----------- | ----------------- |
| File size   | 5 MiB             |
| Rows        | 5,000             |
| Columns     | 100               |
| Code        | 100 characters    |
| Title       | 500 characters    |
| Description | 10,000 characters |

A workbook that unpacks to more than 64 MiB is refused.

The name can't be that of a bundled framework. A version is never edited:
to correct one, upload the whole list again under the same name with a new
version. The new version becomes current and the earlier one stays
readable. Mappings stay on the version they were made on, and you can
[carry them over](#carry-mappings-to-a-corrected-version) to the new one.

### Map your framework to SCF

An admin or GRC engineer maps each requirement to one or more SCF anchors.
The mappings are your organisation's own
org mappings: no other organisation sees or
uses them, and they are written to the audit log.

1. Open the framework. It shows how many requirements are mapped. Select
   **Show only unmapped** to list the rest.
2. Open a requirement. Under **Map to SCF**, search the catalog by code or
   title and choose an anchor.
3. Choose the relationship, read from your requirement to the SCF control:

   | Relationship    | Meaning                                                    |
   | --------------- | ---------------------------------------------------------- |
   | Equal           | Both ask for the same thing.                               |
   | Subset of       | The requirement asks for less than the SCF control covers. |
   | Superset of     | The requirement asks for more than the SCF control covers. |
   | Intersects with | They overlap, and each asks for something the other lacks. |

4. Give a strength from 0 to 1, a rationale and a source, and add the
   mapping. Add more anchors the same way. **Retire** ends a mapping and
   asks why.

Your controls on a mapped anchor then count toward the requirement, by the
same rules as for a bundled framework. A requirement with no mapping reads
**Not mapped**; one that is mapped but has no coverage shows a strength of 0.

To load many mappings, use **Load mappings from a file** on the framework
page. The file is a CSV or YAML list of overlay edges; the
page shows the `framework`, `framework_version` and `scf_release` values for
this list.

A CSV export of your mappings (`GET /v1/mapping-overlays/export`, or
`atlas-cli mappings export`) loads again as it is. The columns the export
adds are accepted and not written. Retired rows, and rows that match a
mapping you already have exactly, are skipped and counted. An import takes
at most 5,000 rows and 4 MiB, retired rows included, while an export can be
larger: export with `?status=active` to leave the retired rows out.

### Carry mappings to a corrected version

After you add a corrected version, open it. An admin or GRC engineer sees
the active mappings of the newest earlier version that has any, and can
choose another version that has some. They are sorted by what happened to
the requirement's code:

| Group                   | What it means                               | Ticked |
| ----------------------- | ------------------------------------------- | ------ |
| Same code and text      | Code, title and description are unchanged.  | Yes    |
| Text changed            | Same code; the old and new text are shown.  | No     |
| Not in this version     | The code is gone. Nothing can be carried.   | -      |
| Already on this version | The same requirement and anchor are mapped. | -      |

A mapping made on an older SCF release is marked and not ticked: its copy
would not count until remapped.

Nothing is added until you select **Carry over**. Each copy keeps its
anchor, SCF release, relationship, strength, rationale and source, and gets
its own entry in the audit log, naming you and the mapping it was copied
from. The earlier version's mappings stay as they are.

Carrying over writes your mappings, so it takes a sign-in to the web app
([#3329](https://github.com/mgoodric/security-atlas/issues/3329)): a
command-line or API-key token is refused with 403 `web_sign_in_required`.

When a new SCF release is imported, a mapping whose anchor kept its code and
title is carried over. Any other stays on the old release, stops counting,
and the requirement reads **Needs remapping**: map it again and retire the
old mapping. Where the mapping has an open remap proposal, you can instead
approve it on the remap page (`/controls/remap`), under **Your
organisation's mappings**, which does both. A super admin approves the
crosswalk-edge remaps on the same page.

Your own mappings on a bundled framework work the same way here: load them
from a file on the framework page, and **Retire** them on the requirement
page. Add a single one on the audited-under page, which offers it for a
criterion it lists as a gap; for any other, load a one-row file. These
actions are for admins and GRC engineers; everyone else reads the lists.

The audited-under report and its CSV export look up each tested-under
reference in the framework's current version, yours included. If your
framework and a bundled one share a slug, yours wins. In the CSV the last
column, `row_type`, says `gap`, or `unresolved` for a reference that names no
requirement.

## Where SOC 2 v2017 came from

The crosswalk at `data/crosswalks/soc2-tsc-2017.yaml` is a
`community_draft`: each SOC 2 → SCF edge is a project-authored mapping,
not SCF's published crosswalk. The AICPA Trust Services Criteria and the
COSO principles behind CC1-CC5 are copyrighted, so the file carries only
the criterion identifiers, short project-authored titles, and original
one-line summaries. It reproduces no AICPA or COSO wording; the
`LICENSING POSTURE` header in the file says so. Read the criteria
themselves from the AICPA publication.

The SCF anchors the edges point at come from the separately imported SCF
catalog. The SCF bundling decision is captured in
[Plans/canvas/11-open-questions.md](https://github.com/mgoodric/security-atlas/blob/main/Plans/canvas/11-open-questions.md)
under the SCF redistribution item.

### Upgrades re-seed changed SOC 2 edges

The bootstrap imports this file on every boot. When an image upgrade
changes a SOC 2 mapping row (its relationship type, strength, source
attribution or rationale), the next boot updates that edge and re-seeds
its review tier to the tier its source starts at, with an audit row
(ADR 0018 §2). A reviewer's verified tier on a changed edge does not
survive the upgrade; re-review it. A change to a requirement's title or
summary alone updates the requirement and leaves edge tiers alone.

## Next steps

- [First audit →](first-audit.md) — run an end-to-end audit cycle from
  AuditPeriod creation through OSCAL SSP export

---

## Was this helpful?

Tell us in [GitHub Discussions](https://github.com/mgoodric/security-atlas/discussions).
