# 3304 decisions: PDF exports report what really happened

detection_tier_actual: manual_review
detection_tier_target: integration

Both bugs came from the reviews of #3300: a database failure answered 404, and
chrome's error was dropped when the client left.

- **An abandoned render is logged in `pdfrender.Limiter.Do`**, the only place
  that still holds chrome's error. INFO only when every leaf of the error tree
  is the cancellation and the render was short; WARN otherwise. Not ERROR: a
  closed tab is a normal action.
- **`errors.Is(err, context.Canceled)` cannot tell a dead chrome from a closed
  tab**: chromedp v0.24.8 wraps `context.Canceled` in both `browserExitError`
  and the lost-connection error. Recorded on macOS with a chrome the test
  started, during a print: cancel gave `chromedp run: context canceled`, a
  SIGKILL gave `browser process exited: signal: killed: context canceled`. A
  kill and a cancel in the same instant also gave the bare cancel, so that one
  case cannot be told apart.
- **An abandoned render of 30 s or more is WARN.** Ordinary renders take
  seconds and a cold chrome on CI about 20 s (#1847). 30 s is also under a 60 s
  proxy read timeout less the 15 s queue wait, so a hang such a proxy cuts off
  still warns.
- **The line names the request id, path and artifact.** Handlers add the last
  two with `pdfrender.WithExport`; nothing from the document is logged.
- **The questionnaire detail `GET` and the oscal export's catch-all 500** had
  the same faults in small form and are fixed here. The oscal body is now the
  standard `internal error` with a request id.
- **The board-brief and walkthrough exports answer 499 too.** This replaces the
  #3281 decision to change only the three exports that ticket named.
- **The proxy timeout advice is 115 s**, 10 s above the queue wait plus render
  timeout.
