# #3284 - the in-app switch: decisions

detection_tier_actual: manual_review
detection_tier_target: integration

The findings came from the author and reviewer of #3266.

## D1. The channels are independent

Turning in-app off hides the kind from `/notifications` and its unread count
(`notify.HiddenInApp`). Email, Slack and webhook follow their own switches, as
decision logs 542 D2 and 583 D2 record. Decided in review of #3299, which
reversed the first version's coupling: that silenced audit-note replies on
channels the user had left on.

A hidden row can never be marked read, so a channel counts it once: only if it
is newer than a mark set from that channel's last `sent` claim in
`email_delivery_log` or `channel_delivery_log` (`notify.SentHidden`). No new
table.

The rule is that missing a row is worse than sending it twice. #3315 replaced
the first version of the mark, which could lose rows.

- The mark is the claim's `created_at` (the digest transaction's start, not
  `sent_at`) less `notify.DigestOverlap`, one hour. A row is stamped with the
  start of its writer's transaction and can commit after a digest has read.
  The staleness rollup writes all of a tenant's users in one transaction, and
  its `created_at` also precedes its wait for the tenant's advisory lock.
- A row created within the hour before a sent digest is counted again in the
  next one.
- A row whose transaction runs longer than the overlap past the digest's start
  can still be missed by that channel.
- A kind whose preference for the channel changed since the mark counts again:
  all unread ones of that kind, after each change, however old and whether or
  not the channel already sent them. So a row the channel left out while the
  kind was off is sent once it is on. A change within the hour before a digest
  counts them in the digest after it too. `updated_at` on a preference moves
  only when its value changes.
- Pending and failed claims do not count, so a failed send is tried again.
- With no sent claim, every unread hidden row counts.
- The digest counts by type in one query with no row limit, so old, read or
  muted rows cannot crowd out others (it was the 500 first rows of the list).
- Still open: a kind hidden by a switched-off module or by module access is
  left out after the count, so a digest sent for other kinds moves the mark
  past its hidden rows. Of the kinds with a switch this covers
  `policy_ack_due` and `risk_review_overdue`, which have no producer.

A digest links to `/notifications`, which does not list a hidden kind until
in-app is turned on. The help page says so.

Control-owner assignment and stale evidence keep the earlier behaviour: no row
is written while in-app is off, so no channel has anything to send.

## D2. Read filter for all kinds, write gate kept for two

The list and the unread count leave hidden kinds out; rows are kept and return
if the switch is turned on again. Control-owner
assignment and stale evidence still skip the write, as before, so what they
would have said while off does not return.

## D3. Kinds

| Type                                   | Switch                  | Before #3284          | In the app now  |
| -------------------------------------- | ----------------------- | --------------------- | --------------- |
| audit_note.reply                       | audit_note_reply        | listed, digested      | hidden          |
| evidence.staleness                     | evidence_staleness      | old rows still listed | hidden          |
| control.owner_assigned                 | control_owner_assigned  | old rows still listed | hidden          |
| audit_period_assignment                | audit_period_assignment | no producer           | hidden if added |
| policy_ack_due                         | policy_ack_due          | no producer           | hidden if added |
| risk_review_overdue                    | risk_review_overdue     | no producer           | hidden if added |
| control.drift                          | control_drift           | no producer           | hidden if added |
| decision.overdue                       | none                    | listed                | listed          |
| access_review_due                      | none                    | listed                | listed          |
| security_training.overdue              | none                    | listed                | listed          |
| personnel_security.offboarding_overdue | none                    | listed                | listed          |
| backup.failure                         | none                    | listed                | listed          |
| tenant.last_admin_deprovisioned        | none                    | listed                | listed          |

## D4. Order and paging

Unread first, newest first in both groups (read rows were earliest-read first).
`next_cursor` carries the last row's read flag as returned, its `created_at` in
microseconds and its id; looking the row up by id instead would jump to the
read group once it was marked read. A row marked read between pages can come
round again, and the page drops the repeat. `offset` still works for API
callers.

The order no longer matches `idx_notifications_recipient_unread_first` past its
`(tenant_id, recipient_user_id)` prefix. One recipient's rows are sorted per
request; no new index.
