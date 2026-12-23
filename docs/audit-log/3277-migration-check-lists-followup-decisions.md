# 3277 — CHECK-list check follow-up: decisions log

Issue: mgoodric/security-atlas#3277.

## Detection-tier classification

- **detection_tier_actual:** manual_review. The review of PR #3267.
- **detection_tier_target:** unit. Each silent or blocked form is a small
  input to the checker.

## Decisions

### D1 — a new constraint name is documented, not matched

Matching an old constraint to a new one by table or column would be a guess.
The README and the `RENAME CONSTRAINT` error say a new name is not compared.

### D2 — `RENAME TO` and `LIKE` are read, not switched off by a marker

A marker that skipped the statement would drop the table's history, and later
removals would pass. So the check follows the rename, and copies what `LIKE`
copies. A removal through either still takes the usual removal marker. This
supersedes the `RENAME TO` refusal in 3265 D1.

History already under the new name is kept, so building `t_new` and renaming
it over `t` is compared with `t`.

### D3 — a policy string needs no marker

`WITH` is reserved, so `WITH CHECK (` cannot be a CHECK constraint.

### D4 — the merged down file is edited

`deploy/docker/bootstrap/migrate.sh` records filenames only and never runs a
down file, and merged down files have been edited before (#2075, #2335,
#2529). "Merged migrations are not edited" in `exceptions.txt` is about
applied up files. Only the `super_admin_audit_log` list changed; the
`me_audit_log` half already matched the state before its up file. Its
exceptions line is gone.
