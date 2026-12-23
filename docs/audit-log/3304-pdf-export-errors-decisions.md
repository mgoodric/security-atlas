# 3304 decisions: PDF exports report what really happened

detection_tier_actual: manual_review
detection_tier_target: integration

Both bugs came from the reviews of #3300: a database failure answered 404, and
chrome's error was dropped when the client left.

- **An abandoned render is logged in `pdfrender.Limiter.Do`**, the only place
  that still holds chrome's error. WARN when the error is not the cancellation
  (chrome failed), INFO when it is (a closed tab). A hung chrome whose client
  gives up returns only the cancellation, so that case is logged too and
  `elapsed` shows the hang. Not ERROR: a closed tab is a normal action.
- **The board-brief and walkthrough exports answer 499 too.** This replaces the
  #3281 decision to change only the three exports that ticket named.
- **The proxy timeout advice is 115 s**, 10 s above the queue wait plus render
  timeout.
