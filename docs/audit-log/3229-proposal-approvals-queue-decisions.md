# #3229 — AI proposals in the Approvals queue

| Call                            | Decision                                       | Why                                                                                                            |
| ------------------------------- | ---------------------------------------------- | -------------------------------------------------------------------------------------------------------------- |
| Where the plain words come from | The server (`writeproposals.Review`)           | It resolves ids to titles under RLS, and the queue row, needs-attention and the review page read one sentence. |
| Who gets current values         | Only `authz.IsTenantAdmin` callers             | Every role may read a proposal, but not every role may read the records it names.                              |
| Unnamed `tool_input` keys       | Shown as "Other input <key>"                   | Nothing is approved unseen.                                                                                    |
| Self-approval filter            | Not applied to proposals                       | The proposer is the AI; the person it acted for may confirm (#3031 D3).                                        |
| Module switched off             | The proposal stays listed                      | Confirm already refuses with a reason (#2175), and it must stay rejectable.                                    |
| Who can reject without a reason | The API still accepts it; the web requires one | The ticket asks the person to be asked; the API contract is unchanged.                                         |
| 5xx apply failures              | Show the BFF's generic "platform error"        | Every relay masks 5xx bodies (#2704).                                                                          |

detection_tier_actual: none
detection_tier_target: none
