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
- `CHROME_DEBUG_URL` had a second fixed limit on every export: chromedp's 10s
  websocket dial timeout, which answered 500. `PrintHTML` now sets
  `remote.WithDialTimeout(0)`.
- One limit remains: for a bare address such as `http://host:9222`, chromedp
  asks `/json/version` for the websocket address under a fixed 20s limit with
  no option to change it. A lookup that runs past it still answers 500.
  `3239.fixed.md` names the exception.
- The slow-start test stalls a `CHROME_DEBUG_URL` websocket dial for longer
  than 10s, so it needs no Chrome. A slow local launch ends at the same render
  context.
