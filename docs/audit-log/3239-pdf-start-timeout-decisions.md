# 3239: chromedp browser-start limit

- **Decision:** `chromedp.StartTimeout(0)` rather than a larger fixed value.
  A fixed value would cap `ATLAS_PDF_RENDER_TIMEOUT` when an operator raises it.
  Every production caller of `PrintHTML` already passes a deadline
  (`pdfrender.Limiter.Do`, or the policy handler's `pdfRenderTimeout`).
- **Tests:** the chromedp tests set a 3-minute launch limit of their own, since
  `t.Context()` carries no deadline.
- **Rejected:** a warm-up step in the unit job (a workaround, #2751) and a retry.
- detection_tier_actual: unit
- detection_tier_target: unit
