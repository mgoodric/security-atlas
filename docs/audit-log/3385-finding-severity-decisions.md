# #3385 — severity and close time for audit findings

- **D1. Events, not columns.** `audit_notes` is append-only (slice 029), so a
  rating and a close are rows in `audit_finding_events`, also append-only. The
  current severity is the latest rating.
- **D2. A finding is a shared top-level note of type finding.** Replies are
  discussion; `auditor_only` notes are private drafts.
- **D3. Who may rate or close:** an admin, the finding's author, or an auditor
  assigned to the period. A GRC engineer cannot rate or close someone else's
  finding: the auditee would be moving a board metric. The handler enforces
  it.
- **D4. The close time is the server clock.** `atlas_app` holds no INSERT on
  `created_at`. One close per finding, no reopen.
- **D5. Lowering a severity or closing needs a reason,** and the history is
  shown, because lowering can take a finding out of the metric.
- **D6. Frozen periods accept ratings and closes;** remediation usually follows
  the freeze. The OSCAL export is unchanged.
- **D7. The SLA deadline runs from when the finding was raised,** also when it
  is rated later. Population: findings open, or closed in the last 90 days, so
  an old overdue finding does not drop out.
- **D8. An author may close their own finding, and it counts.** Accepted: an
  engineer can raise a P0, close it the same day and add a "met". The
  `closed_by_author` detail on the metric makes that visible.
- **D9. After the close, an unrated finding is rated once;** then the severity
  is fixed, so a late P0 cannot be lowered out of the metric. The database
  refuses the rest, under the same advisory lock as the store.

detection_tier_actual: manual_review
detection_tier_target: integration
