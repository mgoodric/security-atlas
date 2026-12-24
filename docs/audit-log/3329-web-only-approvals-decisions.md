# #3329: approvals that take a web sign-in (decisions log)

- detection_tier_actual: manual_review
- detection_tier_target: playwright

The bug: the board-pack page offered section approval to super-admins only,
while the API admits tenant admins. It was harmless while a key could approve.

## D1: One rule, one list

`internal/api/websignin_gate.go` lists the routes; the check is the signed
`atlas:web_sign_in` claim from #3230.
`testdata/keytoken_writes.golden` marks each one `web`, and a route whose path
says approve or confirm must be marked or listed as deliberately open.

## D2: The deliberate limit

These stay approvable with a key: exceptions, policies, framework scopes, risk
acceptances, manual attestations, and the policy and board-pack `publish`
routes. The OAuth device approval is its own browser flow.

## D3: Related writes left open

Not approvals, so not gated. What an assistant holding a tenant admin's API key can still do:

| Route group                                                                                                                            | What a key can still do                                                                                                   |
| -------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| Reject (AI answers, SCF mapping suggestions, AI proposals, board narrative drafts, import rows, remaps, risk acceptance, OSCAL claims) | Turn down a pending item, so a person's queue can be emptied without them.                                                |
| Keep legacy (control and overlay remaps)                                                                                               | Close a remap for good, keeping the old mapping. The crosswalk-edge one needs a super-admin.                              |
| Staging and close (control and risk imports, risk import values, closing risks and incidents)                                          | Stage rows, set their values, close a batch or record. Nothing staged becomes real without a web approval.                |
| Crosswalk edge tier                                                                                                                    | Nothing: super-admin only, and a key exchange never carries that claim. A super-admin's command-line login does carry it. |
| Framework-version migration decision                                                                                                   | The same as the edge tier: nothing with a key, open to a super-admin's command-line login.                                |
| Direct control anchor (`POST /v1/controls/{id}/anchor`)                                                                                | Set a control's SCF anchor and fit directly, which is the effect an approval would have.                                  |

## D4: CLI commands stay as messages

The stopped commands stay registered and accept their old arguments, so a
script that runs one is told where to go. They call nothing.

## D5: AI board narrative

`/v1/board/narrative/approve` is gated and has no page, so it cannot be
approved until the page in #3440 ships.
