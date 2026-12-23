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
is newer than that channel's last `sent` claim in `email_delivery_log` or
`channel_delivery_log` (`notify.RepeatsHidden`). No new table.

- The mark is the claim's `created_at`, not `sent_at`. The claim is inserted
  after the rows are read, but `created_at` defaults to `now()`, the digest
  transaction's start, so a row written during the send counts next time.
- A row committed between that start and the read is counted now and is also
  newer than the mark, so it counts again the next day: a rare repeat, never a
  loss.
- Pending and failed claims do not count, so a failed send is tried again.
- With no sent claim, every unread hidden row counts.
- A producer whose transaction began before the digest's and committed after
  the digest read its rows would be missed by that channel. The hidden kinds
  with a producer are written in short transactions.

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
