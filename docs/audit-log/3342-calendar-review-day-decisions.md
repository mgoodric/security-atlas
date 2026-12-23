# #3342 — one review day in both dashboard lists: decisions

detection_tier_actual: manual_review
detection_tier_target: unit

## D1 — correct the release note, not the event description

The ticket offered either. The note is the smaller change and leaves the
ICS output as it is, so subscribers see no second round of rewritten
events.

## D2 — a `local-date` timestamp style

`date` formats in UTC for calendar days (#2084 D2) and stays that way.
`local-date` is the day a real instant falls on for the viewer.
`dueDateStyle` picks between them from `eventTimeZone`, so "Needs
attention" follows the same day/instant record as "Coming up".

## D3 — `event-day.ts` joins the CI shared set

`event_day_sync_test.go` parses it. Without this, a PR changing only that
file would skip the Go tier and the test.
