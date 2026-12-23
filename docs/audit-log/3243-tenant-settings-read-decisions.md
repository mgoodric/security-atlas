# #3243 — tenant settings read: build-time decisions

## D1 — one hook for the two controls that read the tenant row

The gate-policy and self-approval controls share one read/write hook, so the
rules for an unread, stale or failed value cannot drift apart. Each keeps its
own query key, so a failed save of one does not reset the other.

## D2 — any read in flight hides the control

A cached value is not shown while a read runs. Refetch on window focus is off
for these two queries, so returning to the tab does not hide an open edit.

## D3 — super admin with no role: no product change

`has_tenant_role` is true for a super admin, the platform admits them to the
tenant routes and Settings renders the section, so they use both settings. The
e2e test now proves it.

## Detection tier

- detection_tier_actual: manual_review
- detection_tier_target: playwright
