# 3214 — approve a control import row as Not mapped yet

| Decision                 | Choice                                                                       | Why                                                                                        |
| ------------------------ | ---------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------ |
| Value name               | `not_mapped_yet`, approve field `not_mapped`                                 | `unmapped` already names `anchor_fit: none` in the glossary and ADR 0013.                  |
| Representation           | A fourth `anchor_fit` value                                                  | The filter, export and API filter already carry `anchor_fit`, and a bundle round-trips it. |
| Anchor                   | Refused, by the bundle validator and a CHECK                                 | Coverage credit flows through `scf_anchor_id` whatever the fit.                            |
| Note                     | Optional                                                                     | Nothing has been decided, so there is nothing to explain.                                  |
| Import row and audit log | A `not_mapped` column; approval requires an anchor or the marker, never both | The audit row records the choice, not an unexplained NULL.                                 |
| SCF release              | Not needed to approve in this state                                          | No anchor is bound.                                                                        |
| Mapping it later         | Re-upload the bundle (new version)                                           | Same rule as any fit change (#2023).                                                       |

detection_tier_actual: none
detection_tier_target: none
