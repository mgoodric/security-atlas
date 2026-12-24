# #3329: approvals that take a web sign-in (decisions log)

- detection_tier_actual: manual_review
- detection_tier_target: playwright

The bug: the board-pack page offered section approval to super-admins only,
while the API admits tenant admins. It was harmless while a key could approve.

## D1: One rule, one list

`internal/api/websignin_gate.go` lists the routes; the check is the signed
`atlas:web_sign_in` claim from #3230.
`testdata/keytoken_writes.golden` marks each one `web`, and a route whose path
says approve or confirm, or that writes under `/v1/mapping-overlays`, must be
marked or listed as deliberately open. A new one under another name is only
made to declare itself.

Accepting an OSCAL vendor claim and setting its SCF anchor are a person's
decision about a mapping, so both are gated; the component-definition page
does both.

## D2: The deliberate limit

These stay approvable with a key: exceptions, policies, framework scopes, risk
acceptances, manual attestations, and the policy and board-pack `publish`
routes. The OAuth device approval is its own browser flow.

## D3: Related writes left open

Not approvals, so not gated. What an assistant holding a tenant admin's API key can still do:

| Route group                                                                                                                                             | What a key can still do                                                                                                          |
| ------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------- |
| Reject (AI answers, SCF mapping suggestions, AI proposals, import rows, remaps, risk acceptance, OSCAL claims; board narrative drafts once #3445 lands) | Turn down a pending item, so a person's queue can be emptied without them. Rejecting a crosswalk-edge remap needs a super-admin. |
| OSCAL claim needs-info                                                                                                                                  | Park a pending vendor claim.                                                                                                     |
| Keep legacy (control and overlay remaps)                                                                                                                | Close a remap for good, keeping the old mapping. The crosswalk-edge one needs a super-admin.                                     |
| Staging and close (control and risk imports, closing risks and incidents)                                                                               | Stage rows, close a batch or record. A staged row becomes a control or risk only on a web approval.                              |
| Risk import values (`PUT /v1/risks/imports/{id}/values`)                                                                                                | With `create`, make a real risk category or theme.                                                                               |
| Crosswalk edge tier                                                                                                                                     | Nothing: super-admin only, and a key exchange never carries that claim. A super-admin's command-line login does carry it.        |
| Framework-version migration decision                                                                                                                    | The same as the edge tier: nothing with a key, open to a super-admin's command-line login.                                       |
| Direct control anchor (`POST /v1/controls/{id}/anchor`)                                                                                                 | Set a control's SCF anchor and fit directly, which is the effect an approval would have.                                         |
| Control bundle upload (`POST /v1/controls:upload-bundle`)                                                                                               | Set a control's mapping from the bundle.                                                                                         |
| No fit (`POST /v1/controls/{id}/no-fit`)                                                                                                                | Record that no SCF anchor fits a control, which sets its mapping.                                                                |
| Framework removal (`POST /v1/frameworks/{id}/removal` and the version route)                                                                            | Remove an uploaded framework, which retires your own mappings on it.                                                             |

## D4: CLI commands stay as messages

The stopped commands stay registered and accept their old arguments, so a
script that runs one is told where to go. They call nothing.

## D5: AI board narrative

`/v1/board/narrative/approve` is gated, so approving an AI board narrative
needs the web page from #3440.
