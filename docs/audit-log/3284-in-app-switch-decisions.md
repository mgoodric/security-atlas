# #3284 - the in-app switch: decisions

detection_tier_actual: manual_review
detection_tier_target: integration

The findings came from the author and reviewer of #3266.

## D1. In-app off stays coupled to the digests, for every kind

Turning in-app off hides the kind from `/notifications` and its unread count,
and leaves it out of the email, Slack and webhook digests. One rule, in
`notify.HiddenInApp`.

The alternative was to keep the channels independent and count a hidden row
once. A digest carries only counts and a link to `/notifications`, so it would
send the reader to a page that does not show the rows, and they could never
mark them read. Independent channels would also need a per-channel watermark to
stop the daily re-send.

Behaviour change: before, only control-owner assignment and stale evidence
were silenced in digests (their rows are not written). A user with in-app off
and email on for another kind, such as audit-note replies, was emailed and no
longer is.

## D2. Read filter for all kinds, write gate kept for two

The list, the unread count and the digest queries leave hidden kinds out, so
rows are kept and return if the switch is turned on again. Control-owner
assignment and stale evidence still skip the write, as before, so what they
would have said while off does not return.

## D3. Kinds

| Type                                   | Switch                  | Before #3284          | Now             |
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
