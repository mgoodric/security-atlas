# 3319 — the control import asks how well the anchor fits

| Decision                           | Choice                                                                                                    | Why                                                                                                                 |
| ---------------------------------- | --------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| Several rows at once               | Approve-clear takes one answer per row (row, anchor shown, fit, note) and approves only the answered rows | One action for many controls, with no blanket "exact". There is no "answer all" control on the page or in the CLI.  |
| Anchor in an answer                | The SCF code the person was shown; the row is skipped when its top candidate has changed                  | A rerank can change the top candidate between the question and the answer.                                          |
| Single approval from the page      | Sends `scf_id`, not `candidate_rank`                                                                      | Same reason.                                                                                                        |
| Approval by rank (API, CLI)        | `expected_scf_id` required with `candidate_rank`; a mismatch is a 409                                     | The same rerank gap, for callers who name a rank (review round 1).                                                  |
| Answers per approve-clear          | At most 1,000, in a 16 MiB body                                                                           | 5,000 answers with full notes did not fit the body limit (review round 1).                                          |
| `exact` in the bundle              | Written as `anchor_fit: exact`                                                                            | A stated fit reads differently from an absent key, which means nobody was asked.                                    |
| Note with `exact`                  | 400 on both routes                                                                                        | It would be dropped.                                                                                                |
| Bundle upload without `anchor_fit` | Still allowed, and still reads as `exact`                                                                 | Requiring it would refuse existing and exported bundles, and adding the key to one versions the control.            |
| Note length on bundle upload       | 2,000 characters, only for a note the upload introduces                                                   | Settle and remap rebuild stored manifests; an older long note must not break them.                                  |
| Existing note for a `none` control | Shown inside the question on the unmapped page                                                            | The question takes focus, which can scroll the card's note out of view.                                             |
| Existing note in an import         | Not shown                                                                                                 | A pending row has no control. A row whose control ID is already on a control is marked duplicate and writes no fit. |
| Release lock                       | `FOR SHARE` on the current SCF release row                                                                | Making a newer release current updates that row first, so it waits for the write.                                   |
| Existing records                   | Not rewritten                                                                                             | Ticket scope.                                                                                                       |

## Defects found

| Defect                                                                                                                   | Caught by     | Should have been caught by |
| ------------------------------------------------------------------------------------------------------------------------ | ------------- | -------------------------- |
| The fit check ran before the implementation-type check, changing which 400 a bad request got                             | integration   | integration                |
| The upgrade note told script owners to use a form that #3329 refuses in the same release                                 | manual_review | manual_review              |
| The page hid why a row was skipped, dropped its answer, and counted unanswered rows as not approved                      | manual_review | playwright                 |
| `urn:`, braced and unhyphenated row IDs passed the up-front check and failed later, one with a 500                       | manual_review | unit                       |
| The clear-rows panel kept saying no row was clear after the suggestions arrived                                          | manual_review | playwright                 |
| Approval by `candidate_rank` did not name the anchor that was judged                                                     | manual_review | integration                |
| Focus was not returned on Cancel in Safari, and not moved on a repeat pick                                               | manual_review | playwright                 |
| The CLI downloaded the whole row list once per answer                                                                    | manual_review | unit                       |
| The answer count limit did not fit inside the body size limit                                                            | manual_review | integration                |
| The answer limit was applied only after the whole body was decoded                                                       | manual_review | unit                       |
| The 413 message on single approve and reject told the caller to send fewer answers                                       | manual_review | integration                |
| No test covered `answers` given twice, a `null` element or text after the body; the first and last were accepted (#3396) | manual_review | unit                       |

detection_tier_actual: manual_review
detection_tier_target: unit
