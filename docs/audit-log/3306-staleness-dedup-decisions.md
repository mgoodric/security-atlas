# 3306 - staleness alert dedup and weekly digest: decisions log

- detection_tier_actual: manual_review
- detection_tier_target: integration

(Both defects were found by the review of PR #3305. A test that ran the rollup
across several windows, or started it away from Monday 09:00, would have caught
them.)

## D1 - A control that never had evidence does not alert

It is stale by the read model's definition (`ValidUntil == nil`), but it never
went from fresh to stale, and the alert copy says it "has crossed its freshness
threshold". A newly imported catalog is entirely in this state, so alerting
would raise one alert per control. It stays in the digest's stale count. If its
first evidence is already past the window, it alerts then.

## D2 - No migration: the claim ledger holds the episode

`staleness_rollup_log` already has the UNIQUE key and the DELETE grant. The
alert key lost its 6-hour bucket (`alert:<control_id>`) and the row is deleted
once the control is fresh or approaching-stale. Newer evidence that is still
stale keeps the claim. "Fresh again" is what a sweep sees in the read model.

A per-tenant advisory lock (namespace 18), taken before the read model is read,
stops a replica with an older read from re-claiming a released control.

## D3 - The first run's summary is that week's digest

A recipient with no `alert:baseline` row has their current stale controls
claimed silently. This needs no new notification subtype and never sends a
summary next to a digest. It applies to new installs, new users and the upgrade
(old-format keys do not match). If the old code already sent this week's digest,
there is no extra summary; those people were already alerted every 6 hours.

An empty read model is not a run, so a sweep that beats the first freshness
refresh cannot use up the first run or the week.

## D4 - The digest is owed from Monday 09:00 UTC until it is claimed

The week key is the ISO week of `now - 9h`, and every sweep tries to claim it.
A week with nothing to report is claimed too, so a control going stale midweek
does not produce a midweek digest. No extra timer was added to hit 09:00
exactly; the copy now says "weekly, after Monday 09:00 UTC".

## D5 - Opted-out users are claimed silently

Turning the in-app switch back on does not release a backlog.

## Known edge

A deactivated user keeps their claims. Reactivated, they get one alert for each
control that went stale while they were away, not a summary.
