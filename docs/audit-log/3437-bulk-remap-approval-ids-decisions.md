# #3437: bulk remap approval takes the proposals that were shown (decisions log)

- detection_tier_actual: manual_review
- detection_tier_target: integration

Supersedes [`3329-web-remap-approval-decisions.md`](3329-web-remap-approval-decisions.md)
D2 (the confirmation by number), and the "selects the tenant's `open`,
`unchanged` proposals" rule of
[`1776-scf-remap-decisions-decisions.md`](1776-scf-remap-decisions-decisions.md).

## D1: A call without ids is refused (breaking)

`approve-unchanged` with no `proposal_ids`, or an empty list, is a 400 that
says what to send. Keeping "approve whatever is open" for a call without ids
would leave the unsafe behaviour one omitted field away, and since #3329 and
#3451 only a web sign-in can approve, so no script depends on it. The web app
is the one caller and sends the list. `atlas-cli catalog remap
approve-unchanged` already only points at the web app.

## D2: At most 500 ids, refused whole above that

A call runs in one transaction, and each control approval writes a new control
revision. 500 matches the page size the remap page reads by. More is a 400 and
approves nothing, rather than approving an arbitrary 500. The page sends the
first 500 in list order and says so on the button (and in the edge dialog).

## D3: Id, status and class are the whole check; no version token

Under the row lock each named proposal must exist for the caller (own
organisation; catalog only for edges), be `open` and be `unchanged`. The
existing approval then checks that the control or legacy edge has not moved. A
re-import never rewrites a proposal's class or successors (it only marks an
open control proposal `rebound`), so no hash of what was shown is needed. The
single approval also accepts a rejected proposal and any class with one
successor, so the bulk path tests status and class itself.

An id of another organisation's proposal, or of a private requirement's edge
proposal, reads as `proposal not found`, the same as an id that does not exist.

## D4: No migration

The edge path still calls `scf_edge_remap_lock_open_unchanged()`, which locks
every open unchanged catalog proposal, and decides only the named ones among
them. A lock function that takes ids would need a migration for no change in
what is approved.
