# #3329: remap approvals and bundled mappings in the web app (decisions log)

- detection_tier_actual: manual_review
- detection_tier_target: playwright

## D1: Edges are approved on the remap page

Supersedes the last sentence of
[`1778-remap-review-page-decisions.md`](1778-remap-review-page-decisions.md)
D3 ("edges are shown, not decided, on this page"). #3329 makes approval a
web-only action, so it needs a page. Edges and the organisation's own mappings
are listed below the control tabs, since either can sit on an anchor with no
control proposal. Reject and keep legacy stay API only.

## D2: Bulk edge approval is confirmed by number

`approve-unchanged` takes no ids, so it approves what is open and unchanged
when the call arrives. The page confirms the count shown and reports the count
approved. Binding the call to the listed ids is #3437.

## D3: "Needs remapping" shows on every framework

It was limited to the organisation's own frameworks (#3220), where alone a
card could act on it. The flag counts the organisation's own mappings only,
and bundled frameworks now have the card too.
