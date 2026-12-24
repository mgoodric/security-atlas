# 3412 — SCIM and group-mapping rows in the unified activity log

detection_tier_actual: manual_review
detection_tier_target: unit

The bug: the first `group_role` sentences read "granted" and "removed",
which is false when the person holds the role from another source. Review
caught it.

## D1. Who sees the rows

The ticket says "the roles that may read the other sources", and the other
sources differ. These two are treated like `module_access`, as tenant
administration:

| Caller                | Row | Payload |
| --------------------- | --- | ------- |
| admin                 | yes | yes     |
| auditor, grc_engineer | yes | no      |
| viewer, control_owner | no  | no      |

The equivalent manual role changes are `me` rows, which viewers and control
owners see only for their own actions.

## D2. Synthetic actors

Neither table names a user or API key as the writer. `scim_audit_log` holds
a SCIM credential id, which the person picker cannot resolve, and
`group_role_audit_log` holds nothing. The actors are `system:scim` and
`system:group-mapping`, which render as "System". The credential id stays in
the payload. A config delete's revoke rows therefore do not name the admin
who deleted the config; that admin is on the `me` row for the delete.

## D3. Wording of group-mapping rows

A row records one mapping source starting or stopping to grant a role, so
the sentences say that. "Removed" is used only when the payload has
`detail.role_removed: true`. Readers without the payload always get the
weaker wording.
