# #3216 — the organisation's own control ID: decisions

detection_tier_actual: integration
detection_tier_target: integration

The one bug found during the work: `?ref=` matched the own ID
case-sensitively, unlike the SCF code and bundle ID.

| Decision                      | Choice                                                                      | Why                                                                                                                      |
| ----------------------------- | --------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------ |
| Which reference is the own ID | The first, in list order, with `system: organisation` and `kind: reference` | `kind: reference` also covers auditors' numbers. `?ref=` and the unmapped-controls list already required `organisation`. |
| Where the rule lives          | SQL function `control_own_id`                                               | The list sorts in SQL; every read selects the same function.                                                             |
| Sort key                      | `sort=scf_id` now orders by the ID shown                                    | Saved URLs and views keep working; with no own IDs the order is unchanged.                                               |
| Searching the Controls list   | A "Control ID" lookup over the existing `?ref=`                             | The list had no search box. Exact match, not free text.                                                                  |
| Pages that showed a UUID      | Resolve through `GET /v1/controls` in the browser                           | Auditors can read it. It lists active versions only, so a row pointing at a superseded version shows what it did before. |
| Export column                 | `org_control_id`, appended last                                             | Positional consumers keep working.                                                                                       |

## Review round 1

- The risk import review, the approvals queue and evidence on a superseded
  control version now name the control by its own ID. `GET /v1/evidence/{id}`
  gained a `control` object, the shape the evidence list already returns.
- The evidence control filter offers every control with an own ID, anchored or
  not, sorted by the ID each label leads with.
- The list response carries `has_org_control_ids`, so the ID column header
  does not change between pages.
- The typecheck break (a test fixture without the new field) was caught by CI.
  `npm run typecheck`, which covers test files, would have caught it locally;
  bare `tsc` does not.

## Not covered

Left out on the dispatcher's decision: the exception, evidence, sample and
walkthrough exports, the walkthrough PDF and the audited-under report.

Left out as this build's own reading of the ticket, which the review did not
block on: the audit workspace's "Add a control by id" box, action plans,
policy detail, dashboard drift and portfolio panels, checklist, activity log,
notifications, board pack, remap and re-anchoring review pages, personnel
checklists and MCP tool output.

Follow-up for both: #3344.
