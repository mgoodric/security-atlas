# 3257 — policy PDF export through the render limiter

- detection_tier_actual: manual_review
- detection_tier_target: integration

## Decisions

- The limiter sits in `policypdf.Render`, where board, questionnaire and
  walkthrough have it, not in the handler.
- The handler sets no deadline of its own. One would cap
  `ATLAS_PDF_RENDER_TIMEOUT`, and an expired parent context makes
  `Limiter.Do` return the context error (a 500), not `ErrRenderDeadline`.
- A deadline or a full queue answers 503 with `Retry-After`, matching the
  other exports.
- The slow-start test stalls a `CHROME_DEBUG_URL` connection, so it needs no
  Chrome. It covers the remote-browser path; a slow local launch ends at the
  same render context.
