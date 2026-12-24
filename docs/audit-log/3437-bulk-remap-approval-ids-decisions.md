# #3437: bulk remap approval takes the proposals that were shown (decisions log)

- detection_tier_actual: manual_review
- detection_tier_target: integration

Supersedes [`3329-web-remap-approval-decisions.md`](3329-web-remap-approval-decisions.md)
D2 (the confirmation by number), and the "selects the tenant's `open`,
`unchanged` proposals" rule of
[`1776-scf-remap-decisions-decisions.md`](1776-scf-remap-decisions-decisions.md).

## D1: A call without ids is refused (breaking)

`approve-unchanged` with no list (`proposal_ids` for controls, `proposals` for
edges), or an empty one, is a 400 that says what to send. So is an edge
approval, bulk or single, without a `content_digest` (D3). Keeping "approve whatever is open" for a call without ids
would leave the unsafe behaviour one omitted field away, and since #3329 and
#3451 only a web sign-in can approve, so no script depends on it. The web app
is the one caller and sends the list. `atlas-cli catalog remap
approve-unchanged` already only points at the web app.

## D2: At most 500 per call, refused whole above that

A call runs in one transaction, and each control approval writes a new control
revision. 500 matches the page size the remap page reads by. More is a 400 and
approves nothing, rather than approving an arbitrary 500. The page sends the
first 500 in list order and says so on the button (and in the edge dialog).
What a call skips, the page leaves out of its next call and says so, so rows
that are always skipped cannot hold back the ones after the first 500. A reload
includes them again.

## D3: Edges restate the content shown; controls need only the id

Under the row lock each named proposal must exist for the caller (own
organisation; catalog only for edges), be `open` and be `unchanged`. The single
approval also accepts a rejected proposal and any class with one successor, so
the bulk path tests status and class itself.

An edge can change under an open proposal: a crosswalk re-import rewrites its
relationship, strength, rationale, source attribution and tier in place, and an
edge approval copies those for every organisation. So the list gives each
proposal a `content_digest` of them, the requirement, the successors and the
target release, made as the removal preview's digest is (#3327). Both edge
approvals restate it. The content is compared after `scf_edge_remap_decide`
has locked the edge, in the same transaction, and a difference rolls the
approval back: `changed since you looked`, skipped in bulk and a 409 for a
single approval. A missing digest is a 400.

A control proposal needs no digest. The card shows the control's title and
bundle id, the two anchors and the releases. A re-import never rewrites a
proposal's class or successors (it only marks an open control proposal
`rebound`). An imported release's anchors are frozen: the trigger of
`20260916000000_scf_anchor_immutability.sql` rejects a change to their code,
family, title, description or subtopics. And a title change makes a new control
version, which the approval already skips. In-place control updates change the
description, references, fit note and query descriptions. The card's heading
does show one of the references, the organisation's own control ID, so that can
change while the page is open. It is still the same control on the same anchors,
and the approval carries the control's current manifest forward.

An id of another organisation's proposal, or of a private requirement's edge
proposal, reads as `proposal not found`, the same as an id that does not exist.

## D4: The lock takes the named ids

Migration `20261359000000` replaces `scf_edge_remap_lock_open_unchanged()`
with a form that takes the ids. The old one locked every open unchanged edge
with `NOWAIT`, so a decision on an edge the call did not name refused it. The
app role holds no `UPDATE` privilege, so the lock stays in a
`SECURITY DEFINER` function.

## D5: An invalid stored manifest skips that control

A control whose stored manifest no longer validates is skipped with the reason
in bulk (409 for a single approval); the others are approved. Any other
unexpected error still rolls the whole call back.
