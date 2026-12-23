# #3369 — metric evaluators read with the tenant set

- **D1. One transaction per read.** Each evaluator query runs in its own
  tenant-scoped transaction (`tenantDB.scanRow`), not in the scheduler's
  observation transaction. A SQL error there would abort that transaction and
  cost every other evaluator its row.
- **D2. Two guards for new evaluators.** A unit test refuses pool access in the
  evaluator files, and an integration test runs every registered evaluator on
  the app role and fails on a name with no expected value. The unit test alone
  cannot see a query made through another package; the integration test alone
  needs someone to seed the right rows.
- **D3. A non-numeric score field is unscored.** `open_risk_financial_exposure`
  now counts only JSON numbers, as `risk.ScoreValue` does. Scores stored as
  strings before #2490 would otherwise fail the `::numeric` cast on every sweep
  (`"high"`), now that the query sees rows. A numeric string such as `"4"` is
  unscored too.

detection_tier_actual: manual_review
detection_tier_target: integration
