# #3369 — metric evaluators read with the tenant set

- **D1. One transaction per read.** Each evaluator query runs in its own
  tenant-scoped transaction (`tenantDB.scanRow`, or `tenantDB.read` where it
  reads through sqlc), not in the scheduler's observation transaction. A SQL error there would abort that transaction and
  cost every other evaluator its row.
- **D2. Two guards for new evaluators.** A unit test refuses pool access in the
  evaluator files, and an integration test runs every registered evaluator on
  the app role and fails on a name with no expected value. The unit test alone
  cannot see a query made through another package; the integration test alone
  needs someone to seed the right rows.
- **D3. Exposure follows `risk.ScoreValue`.** The evaluator calls it on each
  residual (`score`, then `severity`, then likelihood x impact), so a
  platform-derived `{"score": ...}` residual counts and a non-number falls
  through, never failing the sweep. FAIR risks are out of the sum because their
  score is dollars. Closed risks are out: the metric is about open risks.
  Aggregated parents with open children are out, so a child is not counted
  twice. `open_risks_count` still includes FAIR risks and parents.
- **D4. Program effectiveness counts what applies now:** active control
  versions, and the scope cells of each control's latest live run (#2688).
- **D5. Policy attestation follows `ListPoliciesWithAckRate`'s rule**, so it
  cannot disagree with the policies list. The value is summed over published
  versions. #3385 reads the two counts with `CountPolicyAcknowledgments`; a test
  holds the two queries equal.
- **D6. Critical-findings SLA is "no data"** until findings store severity and
  close time (#3385). It supersedes the constant 0.0 of slice 076 D8. #3385
  measures it and supersedes this.

detection_tier_actual: manual_review
detection_tier_target: integration
