# #3326 — today's items, all-day dates in the feed, one day per review

detection_tier_actual: manual_review
detection_tier_target: integration

## D1 — the default window starts at 00:00 UTC today

A calendar day is stored as 00:00 UTC, so a window starting at `now` leaves
today's items out. `from` now defaults to the start of today's UTC date, the
day `duedate.Status` and the dashboard's "Coming up" already use. The default
`to` stays `now + 90 days`.

A viewer west of UTC, in the evening, is already on the next UTC day, so the
list no longer holds their local "today". Their zone is not known to the
server.

## D2 — the feed sends calendar days as `VALUE=DATE`

Every type but `control` is a calendar day, the split D1 of the 3318 log
makes; an unknown type is one too. The event has no `DTEND` (RFC 5545 §3.6.1:
a `DATE` start alone lasts one day) and has `TRANSP:TRANSPARENT`, because an
all-day event is busy time by default and the old zero-length instant was not.

## D3 — existing subscriptions

UIDs are unchanged. A subscription re-reads the whole feed, and RFC 5545
§3.8.4.7 makes the UID the identity of an event, so each entry is expected to
change in place from a timed entry to an all-day one.

That is **not verified** in Google Calendar, Apple Calendar or Outlook. A web
search on 2026-12-23 found no vendor documentation of what a subscribed
calendar does when an event changes from a date-time to a date, and nothing
was tried against a live account. If a client keeps a stale or doubled entry,
removing the subscription and adding the URL again reloads the feed. Refresh
timing is the client's own, so the change does not appear at once.

No `SEQUENCE` is added: the feed keeps no revision count, and sends none when
an event's date moves either.

## D4 — the dashboard panel reads dates in UTC until hydrated

The panel is rendered on the server from the prefetch, which does not know the
viewer's zone. It shows UTC days in the server's order until hydration, then
places control reviews on the viewer's day (`useHydrated`, as `<Timestamp>`
does). The dashboard export is built on the server and stays in UTC.
