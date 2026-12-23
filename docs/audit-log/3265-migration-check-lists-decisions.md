# 3265 — Dropped CHECK-list values: decisions log

Issue: mgoodric/security-atlas#3265.

## Detection-tier classification

- **detection_tier_actual:** manual_review. A reviewer saw that #3252 had
  dropped the five invite audit actions #3240 added.
- **detection_tier_target:** contract. A CI check comparing each CHECK
  definition with the one before it.

## Decisions

### D1 — parse the SQL; no database

The ticket allows a parser if parsing is reliable enough. It is, today: no
migration builds a constraint from a string, renames a constraint or renames
a table. SQL built from a string that would write a CHECK, and both renames,
are errors, so a future one cannot pass unread.

One-off proof on PostgreSQL 16 (2026-12-23): every up file was applied in
order with `psql`, then every down file in reverse. After each file, all the
parser's constraints and all of `pg_constraint` were compared in both
directions (names, list values, all string literals).

```
262 up files: 77863 constraint comparisons, 244 mismatches
260 down files: 77031 constraint comparisons, 241 mismatches
```

All 485 mismatches are the same non-list literal in
`policy_acknowledgments_acknowledged_at_chk`, which Postgres rewrites from
`'1 minute'` to `'00:01:00'`. No name or list value differed.

A list written as one string (`= ANY ('{a,b}'::text[])`) would hide its values
from the parser and from that comparison alike; no migration has one, and it
is an error.

### D2 — what counts as a value

A value is protected when it is in `IN (...)` or `ARRAY[...]`, or is a string
compared with `=`. It counts as kept when it appears as a literal anywhere in the new
definition. So a regex or interval can change freely, and a value moved
between branches of a compound CHECK is not seen.

### D3 — a bare DROP does not forget

The newest definition survives `DROP CONSTRAINT`, so dropping in one migration
and re-adding a shorter list in a later one still fails.

### D4 — historical removals are listed, not edited

Four files on main already drop values (`audit_periods_export` /
`vendors_export`, and `demo_seed_apply` / `demo_seed_teardown`). They are in
`cmd/scripts/migration-check-lists/exceptions.txt`. An entry that no longer
matches fails the check.

### D5 — main's definitions, read when the job runs

As in `check-migration-timestamps.sh` (#2883), CI passes main's fetched tip.
Main's files are read first and the PR's new files after them. A run that
already passed is not re-run when main moves; that is the same limit the
timestamps check has.
