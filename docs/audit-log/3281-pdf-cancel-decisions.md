# 3281 decisions: closing the tab cancels a PDF render

detection_tier_actual: manual_review
detection_tier_target: integration

The bug found during the work: once a closed tab reached atlas, each one was
logged as an ERROR and answered 500. Review of #3300 caught it; the cancel
tests asserted only that the render stopped. They now assert the status and the
log too.

- **The try-again line is keyed on any 503 or 504.** #3271 also required
  `Retry-After` on a 503. The ticket asks for our own message on 503 and 504,
  and a bare 503 left the new tab showing `{"error":"platform error"}`.
- **The questionnaire route answers with the same line**, though its page
  fetches it and maps the status itself.
- **A cancelled request is answered 499 on both sides.** In the web routes,
  because Next logs a thrown abort as a route error. In atlas
  (`httperr.ClientGone`), only when the request's own context is cancelled; a
  `context.Canceled` from anywhere else is still a 500 and an ERROR.
- **Only the three exports the ticket names use it.** The board brief and
  walkthrough PDF handlers are unchanged.
