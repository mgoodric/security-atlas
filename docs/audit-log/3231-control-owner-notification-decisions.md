# 3231 — tell people when they are made a control owner: decisions

- detection_tier_actual: integration
- detection_tier_target: integration

Bugs found while building, all by the integration suite: a never-evaluated
control with a cadence was listed twice (calendar review row and its own
row), and a long-running inconclusive row took the assignment time instead
of the start of its run.

## Calls made

1. **The assigned owner may attest.** The attestation handler admitted only
   the bundle's free-text `owner_role`, so a person named as owner was
   refused. It now also admits the assigned owner who holds `control_owner`,
   `grc_engineer` or `admin`, the roles OPA already admits to the write. The
   rego is unchanged.
2. **A viewer or auditor named owner still cannot attest.** They are notified
   and see the item. Widening the role set is a separate authorization
   decision.
3. **A minimal in-app inbox was added.** Digests linked to `/notifications`,
   which did not exist, so "an in-app notification" had nowhere to appear.
   The page lists the caller's notifications and marks them read.
4. **One notification per request**, written in the assignment transaction.
   With more than one control it links to `/needs-attention` filtered to the
   recipient's controls; each entry keeps its own control link.
5. **Never evidenced** means owned, with a current state that saw no record,
   and no history on any version of the bundle: no ledger record, and no
   evaluation with a `last_observed_at`, a pass or a fail. Those rows use the
   existing `inconclusive` band, and the calendar review row for the same
   control is dropped. Lapsed evidence keeps the seven-day wait; a new bundle
   version of a lapsed control does not count as never evidenced.
6. **Muting** follows the existing per-event preference, which gains
   `control_owner_assigned`.
