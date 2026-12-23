# #3256 - attestation basis, channels, paging: decisions

detection_tier_actual: manual_review
detection_tier_target: integration

The findings came from review of #3244 and #3238.

## D1. Three bases, not two

`authz.HasOwnerRole` passes the admin flag without the role. Calling that
`owner_role` would name a role the attestor lacks, so it is `admin`. Order:
`owner_role` (role held), then `assigned_owner`, then `admin`.

## D2. Where the basis lives

`payload.authorized_by` and `payload.self_assigned_owner` (schema 1.4.0).
The scope must have a value, so for the two non-role bases the
`control_owner` dimension carries the basis itself. A retry under one
idempotency key reuses the first record's basis, as it does `observed_at`.

`manual.attestation` is not an owner-only kind, so a generic push can send a
payload claiming a basis. The evidence page shows the basis only for
`ingestion_path = manual_upload`, which the attest handler sets.

## D3. In-app off still silences digests (documented, not changed)

The ticket allows either. Writing the row anyway and hiding it in the app
would leave an unread row nobody can mark read, and each daily digest counts
unread rows, so it would be re-sent every day. The help page says so.

Not changed: for the other kinds the in-app toggle does not filter the
in-app list at all.

## D4. Where a new owner of several controls is sent

The payload's main link is now `/controls?owner=<id>`: it lists every control
they own, drafts included. Needs attention lists only active controls with
work, so it can be empty for imported drafts and for controls that already
pass. The notifications page does not render the main link; it links each
control, which was never affected.

## D5. Index

A btree on `(tenant_id, control_ref) WHERE length(control_ref) <= 36`, with
that predicate repeated in the needs-attention query. A UUID's text is 36
characters, so the predicate changes no result.

Two other forms were rejected:

- A full btree rejects a long ref (`index row requires 12832 bytes, maximum
size is 8191`); `control_ref` is uncapped pusher text.
- A hash index takes any length but degrades when many records share a ref,
  as a busy control's do. On 200,000 rows with one ref: build 3 to 8 s
  against 70 ms, and 20,000 inserts 0.6 to 1.1 s against about 50 ms (23 ms
  with no index).

Measured on Postgres 16, 1,000,000 records and 500 owned, never-evidenced
controls, as `atlas_app`: 93,782 ms without an index (a sequential scan per
control), 5.5 ms with it. Plain `CREATE INDEX`, as the repo's other
migrations do, so evidence writes wait while it builds.
