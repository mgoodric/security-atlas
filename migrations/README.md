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

CI (`migration-timestamps-check`, in `Repo checks`) fails when an up file drops a value the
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

### A stale list is already on main

Do not edit the merged migration.

1. Add a new migration that restores the missing values, keeping what has been
   added since.
2. In the same PR, add a line for the merged file to
   `cmd/scripts/migration-check-lists/exceptions.txt`:

   ```text
   <merged file>.sql <constraint>: 'a', 'b'
   ```

   If the merged `.down.sql` is reported too, give it its own line.

### What the check compares

Constraints are matched by table and constraint name. **A list re-added under a
new constraint name is not compared with the old one**, so copy the newest list
yourself.

`ALTER TABLE ... RENAME TO` carries the table's history to the new name. The
new name must be one no earlier migration had a CHECK under.
`CREATE TABLE (LIKE ...)` copies columns, and with `INCLUDING CONSTRAINTS` or
`INCLUDING ALL` the CHECKs; the source table must be one the migrations create.

The check reads SQL without a database. Write constraint changes as plain
`ALTER TABLE` / `CREATE TABLE` statements (a `DO` block is fine). Refused:

- SQL built from a string that would write a CHECK. A policy's `WITH CHECK (`
  is not one, so a string that enables row-level security and creates a policy
  is allowed.
- `RENAME CONSTRAINT` and domain CHECKs.
- `RENAME TO` onto a name that already has CHECK history, or inside an
  `EXECUTE` string.
- A string inside `ANY (...)`, `SOME (...)` or `ALL (...)` that is not an `ARRAY[...]`
  element, such as `'{a,b}'::text[]` or `string_to_array('a,b', ',')`.
