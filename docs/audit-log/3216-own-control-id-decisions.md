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

## Not covered

The ticket does not name these, so they are unchanged: action plans,
policy detail, dashboard drift and portfolio panels, checklist, activity
log, notifications, board pack, approvals, remap and re-anchoring review
pages, audited-under report, personnel checklists, MCP tool output, and
the control_id columns of the exception, evidence, sample and walkthrough
exports.
