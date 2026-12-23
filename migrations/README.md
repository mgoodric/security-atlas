# migrations/

[Atlas](https://atlasgo.io) declarative migrations (`schema.hcl`) for the platform Postgres database.

Slice 002 lands the schema for the seven domain entities (Control, Risk, Evidence, Scope, Framework + FrameworkVersion, Policy, FrameworkScope) plus RLS policies and tenancy plumbing.

Empty in slice 001.

## Changing a CHECK list

A migration that adds a value to a CHECK list restates the whole list, so a
list copied from an older file silently removes what another change added.

1. Start from the newest definition on current `main`, not the one your branch
   started from: search `migrations/sql/` for the constraint name and copy the
   last `ADD CONSTRAINT` in filename order.
2. Repeat that after every merge from `main`.
3. In the `.down.sql`, restore the definition that was in force before your up
   file.

CI (`migration-timestamps-check`) fails when an up file drops a value the
newest earlier definition had, or a down file drops one from the definition it
returns to. Run it with `just check-migration-check-lists`; to include what
`main` has gained since you branched:

```bash
git fetch origin main
MIGRATIONS_BASE_REF=FETCH_HEAD just check-migration-check-lists
```

If you mean to remove a value, say so in the file that removes it, naming the
constraint and exactly the values removed:

```sql
-- removes-check-values me_audit_log_action_check: 'old_action'
```

The check reads SQL without a database. Write constraint changes as plain
`ALTER TABLE` / `CREATE TABLE` statements (a `DO` block is fine); SQL built
from a string that would write a CHECK is refused, as are `RENAME TO` and
`RENAME CONSTRAINT`.
