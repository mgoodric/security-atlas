# 3373: links left behind on superseded controls

detection_tier_actual: manual_review
detection_tier_target: integration

The gaps (other replacement paths dropping the counts, counts covering only the
replaced version, a notice that did not survive a reload) were found in the
review of PR #3372.

## D1: count what can move, not what is there

`CarryForward` keeps an owner or risk link on the old id when the active version
already holds it. Counting raw rows would leave the notice up for good after a
successful carry-forward. So each owner or risk counts once, on the newest
superseded version holding it, and not at all when the active version has it.
Exceptions never collide and all count.

## D2: one entry per version

`POST /v1/controls/{id}/carry-forward` moves one old id. A single
`carry_forward_path` cannot clear links spread over several versions, so
`versions` lists each, newest first. The totals and the top-level path stay.

## D3: the read is on `/versions`

`GET /v1/controls/{id}/versions` already had the route, authz, BFF route and
generated type, and is about earlier versions. No new route. The control page
now asks for it on every tab.

So the counts are visible to anyone who can read controls, including a viewer
who may not read exceptions. They are numbers only, and the page is where the
ticket asks for them. No extra gate.
