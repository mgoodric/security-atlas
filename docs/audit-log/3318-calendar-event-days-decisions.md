# #3318 — which calendar events are days and which are instants

detection_tier_actual: manual_review
detection_tier_target: playwright

## D1 — classify by event type, not by the value

`starts_at` carries both meanings, and "is it 00:00 UTC" cannot tell them
apart: a defaulted risk review date and an acknowledgement lapse carry a
time of day and are still read as UTC days.

| Type          | Kind         | Why                                               |
| ------------- | ------------ | ------------------------------------------------- |
| `audit`       | calendar day | `DATE`                                            |
| `vendor`      | calendar day | `DATE` (review and renewal)                       |
| `action_plan` | calendar day | `DATE`                                            |
| `policy`      | calendar day | status is by UTC day; shown in `date` style       |
| `risk`        | calendar day | status is by UTC day; shown in `date` style       |
| `exception`   | calendar day | shown in `date` style                             |
| `policy_ack`  | calendar day | grouped by UTC day, and the title prints that day |
| `offboarding` | calendar day | see D2                                            |
| `control`     | instant      | last evaluation plus cadence, or now              |

## D2 — offboarding is a calendar day

`due_at` is a timestamp and the calendar status compares it as one. But the
manual form sends `<date>T00:00:00Z`, the HR runtime derives it from an end
date, and the personnel security page shows it in `date` style. Placing it
in the viewer's zone would contradict that page west of UTC. A checklist
created through the API with an arbitrary time shows on its UTC day, as it
does on that page.

The API is not the only source of an arbitrary time (#3326). With the due
date left empty in the form, or for an HR event without an end date,
`defaultDueAt` (`internal/personnelsecurity/workflow.go`) stores now + 24
hours. That checklist shows on the UTC day of that instant, which can be a
day later than the viewer's (created Monday 18:00 in Denver in winter, it
shows on Wednesday), while its status turns overdue at the exact time.
