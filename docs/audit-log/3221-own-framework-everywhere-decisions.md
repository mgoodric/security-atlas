# 3221: your own framework wherever a framework is chosen

- detection_tier_actual: manual_review
- detection_tier_target: integration

Own-framework reads that were catalog-only, and the two fixed filter lists
(one of which filtered nothing), were found by reading code.

| Decision                                           | Choice                                                                                                    | Why                                                                                                                                                               |
| -------------------------------------------------- | --------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| SCF in the Controls framework filter               | Left out                                                                                                  | The filter matches frameworks mapped onto SCF, never SCF itself, so it would match nothing.                                                                       |
| SCF in the Audit periods filter                    | Listed                                                                                                    | A period can be held against it.                                                                                                                                  |
| Old filter values                                  | `pci_dss` reads as `pcidss`, `hipaa` as `hipaa_security_rule`, unless a loaded framework has the old slug | They were never the bundled slugs.                                                                                                                                |
| A filter value naming no loaded framework (`gdpr`) | Reads as "all" once the list has loaded                                                                   | A list is never narrowed by a filter its pill cannot show.                                                                                                        |
| Own and bundled framework with one slug            | Own wins                                                                                                  | Matches how control import resolves tested-under codes.                                                                                                           |
| Board packs, briefs, dashboard posture             | No code change                                                                                            | They already read own frameworks under RLS; covered by tests.                                                                                                     |
| OSCAL export                                       | No code change                                                                                            | The SSP names a framework only on an excluded requirement, and that read already includes own frameworks. An export names no framework otherwise, bundled or own. |

Not changed: creating an audit period or framework scope does not check that
the version id is visible to the caller (the foreign key bypasses RLS). This
predates the ticket and needs a follow-up.
