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

Not changed: `v.renewal_date::timestamptz` in `calendar.sql` casts a date in the
session zone. It adds no days.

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
feature-flag-gating, local-invite, metrics-dashboard, module-access,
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
