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
- Other chromedp limits remain, with no option on `remote.NewAllocator` to
  change them: 30s on the TCP connect, 10s on the TLS handshake for `wss`, and
  20s on the `/json/version` lookup for a bare address such as
  `http://host:9222`. Hitting one answers 500. The changelog names them.
- The policy page links to a Next route handler, not the `/v1` rewrite, which
  Next cuts off after 30s. API clients that call `/v1` through the web
  origin still get that cut-off; the changelog names it.
- The web app's download routes use Node `fetch`, which gives up after about
  300s without response headers (measured: 500 at 302s,
  `UND_ERR_HEADERS_TIMEOUT`). Only a render timeout set that high reaches it.
- The error mapping stays local to the policies handler. Sharing it means a
  new package and edits to the board, questionnaire and walkthrough handlers
  and their tests.
- The slow-start test stalls a `CHROME_DEBUG_URL` websocket dial for longer
  than 10s, so it needs no Chrome. A slow local launch ends at the same render
  context.
