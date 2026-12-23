# 3215 — settle the controls not mapped yet

| Decision               | Choice                                                                                               | Why                                                                                                                                             |
| ---------------------- | ---------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- |
| How a choice is stored | A superseding version through `UploadTx`, the path an SCF remap approval uses                        | A fit change always versions (#2023). The manifest changes, so the download matches.                                                            |
| Evidence               | Stays on the old version; the current control's History tab links to it                              | The ledger is append-only (invariant 2) and `?control_id=` has audit-period semantics (#2470), so neither is re-pointed or widened (#3161, D1). |
| Owner, risk, exception | Not carried                                                                                          | Carry-forward is its own tenant-admin step (#3161). #3254 covers warning about links left behind.                                               |
| SCF release            | The client sends the release it showed; the server binds the code within it                          | The SCF reuses codes between releases (#1774).                                                                                                  |
| Who may choose         | A person who is tenant admin, grc_engineer or approver                                               | OPA refuses control_owner a controls write; the handler also refuses machine credentials, as import approval does.                              |
| `none` controls        | Left out of the list; `?control=` still lets one be anchored, but "nothing fits" is not offered      | "Audited under" shows them too, and a link that ends nowhere is not a way of doing it.                                                          |
| Who made a version     | The first recorded uploader (`control_manifest_revisions`), else the row's                           | An in-place prose edit overwrites `bundle_uploaded_by`.                                                                                         |
| Suggestions            | Loaded per opened control; no LLM rerank                                                             | Same crosswalk and keyword ranking as the import, without one retrieval per listed control.                                                     |
| Key-derived tokens     | `allow` for `POST .../anchor` and `.../no-fit`                                                       | They change a control, not secrets, sign-in, access or tenant policy. The import and remap approvals are declared the same way.                 |
| Fit of a picked anchor | Asked every time, neither preselected; the server has no default                                     | `exact` asserts the anchor covers the control; nobody had said so (review round 1).                                                             |
| SCF release            | 409 unless it is the current release                                                                 | An anchor from an outdated release earns no framework credit.                                                                                   |
| Audit row              | New `control_anchor_choice_audit_log`, unified kind `control_anchor_choice`                          | Import approvals and carry-forward each write their own row; the authz entry names neither anchor nor note.                                     |
| Note author            | Derived from the manifests: the first upload, in the run ending at that version, that reads the same | A note can be edited in place or carried into a later version; unknown is shown as unknown.                                                     |

## Defects found

| Defect                                            | Caught by                      | Should have been caught by    |
| ------------------------------------------------- | ------------------------------ | ----------------------------- |
| The two writes were not declared for key tokens   | unit (CI, after main moved)    | unit                          |
| The page title had no site suffix                 | playwright (CI route sweep)    | playwright (not run locally)  |
| `internal/api/controldetail` under coverage floor | integration (CI coverage gate) | integration (tests elsewhere) |

detection_tier_actual: unit, playwright, integration, manual_review
detection_tier_target: unit, playwright, integration, manual_review
