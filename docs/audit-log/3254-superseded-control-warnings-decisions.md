# 3254 — warnings for links left on superseded controls

detection_tier_actual: manual_review
detection_tier_target: integration

Both gaps were found by reading code during the review of #3238.

## Decisions

- **Counts are taken in the upload's transaction**, so a superseding upload
  cannot answer without them. They cover owner, risk and exception rows on the
  superseded id, exceptions in every status, as carry-forward moves them.
  Carry-forward moves further tables (decisions, action plans, changes,
  incidents, checklists); the ticket names three.
- **The page links to the published CLI docs** and shows the command with the
  old control id. The web has no carry-forward action, and adding one was not
  part of the ticket.
- **The upload notice is handed to the new version's page through the query
  cache.** The redirect after a superseding upload is unchanged. A reload drops
  the notice. The risk page's marker lasts, for risk links only.
- **The risk marker is on the detail read only** (`GET /v1/risks/{id}`), not the
  register list.
- **The anchor filter applies to every narrative section**, because all sections
  cite from the same excerpt set. Citations are refused unless they are in that
  set, so filtering it is enough. A tenant whose evidenced controls are all
  unanchored gets no citable control, and the draft is suppressed as uncited.
