# #3302: expired session answers 401 on `/api/*`

detection_tier_actual: manual_review
detection_tier_target: playwright

## Decisions

1. **One click guard, not per-link handling.** A 401 alone does not meet the
   download criterion: the page never sees a native link's status, so a link
   with `download` fails silently and one without shows JSON.
   `lib/auth/api-link-guard.ts`, mounted in `AppShell`, checks `/api/me`
   before following any same-origin `/api/*` link. It covers links added
   later with no work at the call site.
2. **Not `fetch` + blob per download.** That loses the platform's
   `Content-Disposition` filename and holds whole exports in memory.
3. **A failed session check follows the link.** Only a 401 diverts, so an
   unreachable `/api/me` never blocks a working download.
4. **Modified clicks are left to the browser.** Open-in-new-tab with an expired
   session shows the 401 JSON; nothing is saved.
5. **The #3232 device approve/deny exemption stays.** It predates this and its
   routes still answer for themselves.

Safari and Firefox are unverified; the browser checks ran in Chromium.
