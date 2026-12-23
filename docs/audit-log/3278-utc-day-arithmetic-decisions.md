# #3278: days in UTC, the settings save message, e2e seed resets

detection_tier_actual: manual_review (all of it: the review of #3273)
detection_tier_target: integration (day arithmetic); playwright (the save
message and the controls-list seed)

## D1: how days are added in UTC

Fixed periods are written in hours (`INTERVAL '8760 hours'`), which Postgres
adds without the session zone. The calendar's freshness-class `CASE` keeps its
`N days` arms, which `calendar_freshness_sync_test.go` parses, and is added to
the UTC timestamp instead. `changes.sql` and the three metric evaluators took a
nullable reference time so that a test can use fixed dates; production passes
NULL and gets the database clock.

Not changed by #3278: the `DATE`-to-`timestamptz` casts, which add no days.
#3290 changed them (D5).

## D2: the exception cap is a trigger, not a CHECK

A row the old CHECK admitted can be 8761 hours long, one over 365 days in UTC.

| Shape                                                             | Effect on such a row                                              |
| ----------------------------------------------------------------- | ----------------------------------------------------------------- |
| re-added CHECK                                                    | the upgrade fails                                                 |
| CHECK `NOT VALID`                                                 | upgrade passes; every later `UPDATE` (revoke, expiry sweep) fails |
| trigger on insert and on a changed `expires_at` or `requested_at` | upgrade passes; the row keeps its dates and its lifecycle         |

The trigger raises SQLSTATE 23514 with constraint name `exceptions_max_365d`, so
`mapCreateError` is unchanged. The migration warns with the count of rows over
the cap. It rewrites nothing. The application's cap was already
`365 * 24h`, so rows it wrote are within it.

Rollback: the down file restores the session-zone CHECK as `NOT VALID`, so it
runs over any stored row. The CHECK still applies to every later `UPDATE`, so
after rolling back 20261338000000 a row over the restored cap can't be revoked
or expired. In a daylight saving zone that includes a row at the UTC cap whose
year is an hour short there.

## D3: the save message

`useStoredTenantSetting` resets the mutation when a finished read differs from
the value saved. Resetting, not comparing at render: if the other admin puts the
value back, the message still does not return.

## D4: e2e seeds that reset state

Scope: every spec whose seed deletes or overwrites rows, under `fullyParallel`.
A hazard counts when a named test writes or asserts rows that a reset running at
the same time undoes. Found by reading the fixtures and specs; only
`controls-list` was run.

**Real, fixed:** `controls-list`. Its seed deletes the demo user's saved views
and three owner assignments; 27 tests ran split across workers. The file now
uses `mode: "default"`.

**Safe, own tenant, user or rows that no other running test writes:**
admin-bootstrap, audit-periods-vendors-export, audit-workspace, audits-list,
calendar, combined-views-modules, controls-bulk-2141, exceptions-list,
feature-flag-gating, framework-scope-self-approval, local-invite, metrics-dashboard, module-access,
module-links, no-tenant-role, onboarding-hints, org-mapping, period-auditors,
person-names, person-names-2385, policies-list, policy-lifecycle,
risk-hierarchy, risks-list, self-approval-setting, sidebar-nav,
tenant-admin-users, settings-theme.

**Safe, shared tenant:**

| Specs                                                                                             | Why                                                                                                                                                 |
| ------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| control-detail, action-plans-verified-2109, control-detail-tabs, controls-anchor-fit, enum-labels | the reset upserts the same IDs in one transaction; tests only read or mock the data                                                                 |
| dashboard, dashboard-server-component, page-shell                                                 | rewrites the same values; no spec writes those rows                                                                                                 |
| framework-scope-diff, framework-scope-soa, framework-scope-wizard, posture-targets                | resets only the spec's own framework version; serial; `allow_self_approval` is set to true and no unmocked demo-tenant spec depends on it being off |
| settings                                                                                          | already one worker (#3261)                                                                                                                          |

`fixtures/walkthroughs/00-seed.sql` only inserts (`ON CONFLICT DO NOTHING`).

Not checked: re-insertion by `DO NOTHING` of a row a test deleted, and what
`atlas-cli demo seed` writes outside its own tenant.

## D5: a DATE is a UTC day (#3290)

`(d::timestamp AT TIME ZONE 'UTC')`, the form the calendar's vendor review
branch already used. Changed: the calendar's audit period end and vendor renewal
date, and `MinFrozenAtOverlappingWindow`.

The search: every query in `internal/db/dbx` (823) was `PREPARE`d on a migrated
database with `debug_print_parse`, and its parse tree checked for the functions
that convert or compare `date`, `timestamp` and `timestamptz` in the session
zone. A text search misses the implicit ones. Public functions, views and column
defaults, and inline SQL in non-test Go, were searched by text.

| Site                                                                  | Session zone matters                                                       |
| --------------------------------------------------------------------- | -------------------------------------------------------------------------- |
| `ListCalendarEvents`, audit period end and vendor renewal             | yes; fixed                                                                 |
| `MinFrozenAtOverlappingWindow`, both period bounds                    | yes; fixed                                                                 |
| `ListCalendarEvents`, `to_char(acks.lapse_day, ...)` in the ack title | no; the date is converted and formatted in the same zone                   |
| `::timestamptz` on `expires_at`, `next_review_at` and other columns   | no; the column is already `timestamptz`                                    |
| `framework_scopes.effective_from` against the as-of time              | no; `timestamptz` since 20260511000007                                     |
| `vendor_review_due_date()`                                            | no; takes `created_at`'s date in UTC                                       |
| `vendor_review_due_date()` callers                                    | no; `date` results are compared with `date`, and no inline Go SQL calls it |
| `audit_periods_freeze_immutable`                                      | no; compares `OLD` and `NEW` values only                                   |

No other hit was found.
