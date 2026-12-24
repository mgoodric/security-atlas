# 3312: one account per email address: decisions

- **D1. `users_email_per_tenant_unique` stays.** The new index on
  `(tenant_id, lower(email))` is stricter, but `deploy/docker/bootstrap/seed.sql`
  names the exact-case constraint in `ON CONFLICT`.
- **D2. The address lock from #3262 stays.** With the index it is no longer
  needed to keep two accounts apart: with its triggers dropped and
  `lock_user_email` a no-op, the `users`, `scim` and `invites` integration
  tests pass, concurrent sign-ins included. Removing it is a follow-up (no ticket yet), and
  the triggers and the explicit calls must go together: the SCIM replace call
  without the triggers removed is what prevents a deadlock.
- **D3. `UpsertOIDC` reruns once on a taken address.** The checks run before
  the insert, so a SCIM create can commit in between. The rerun links that row
  or refuses. Which rows may be linked by email is unchanged (#1944).
- **D4. The migration does not pre-check.** It creates the index and turns the
  unique violation into a message naming the command, so no address reaches the
  migrate log and there is no window between a check and the build.
- **D5. A conflict is refused, never merged.** SCIM replace and super admin
  assign answer 409. Assign does not link to another principal's row.
- **D6. The command only lists.** Merging or renaming accounts needs a
  person's choice. The documented SQL changes the address alone; removing the
  account goes through the app, which revokes its access and writes the audit
  row.

- detection_tier_actual: none
- detection_tier_target: none
