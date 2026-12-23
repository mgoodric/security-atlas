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

`/controls?owner=<id>`: it lists every control they own, drafts included.
Needs attention lists only active controls with work, so it can be empty for
imported drafts and for controls that already pass.

## D5. Index

Measured on Postgres 16, 1,000,000 records and 500 owned, never-evidenced
controls, as `atlas_app`: 93,782 ms before (a sequential scan per control),
26 ms after. Plain `CREATE INDEX`, as the repo's other migrations do.
