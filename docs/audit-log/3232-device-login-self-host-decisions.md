# #3232 — `atlas-cli login` on the self-host bundle

- detection_tier_actual: production
- detection_tier_target: integration

## Decisions

- **D1. A second URL, not a new issuer.** `ATLAS_ISSUER_URL` is every token's
  `iss` and `aud`; changing its default would invalidate live tokens and the
  bootstrap's `--issuer`. `verification_uri` is built from
  `ATLAS_PUBLIC_BASE_URL`, the variable the notification channels already use
  for links into the web app. The bundle now defaults and forwards it.
- **D2. Two BFF route handlers, not a rewrite.** `next.config` rewrites are
  evaluated at build time (#2024), and a route handler can refuse other
  sites. The handlers read `ATLAS_HTTP_URL` at run time. #2024 is not fixed
  here.
- **D3. Cross-site check.** `Sec-Fetch-Site` decides when present; otherwise
  `Origin` must name the request's host. SameSite=Lax alone admits another
  port on the same host. The platform handlers also require
  `application/json`, because the atlas port is published and reads the
  session cookie.
- **D4. Denied is `access_denied`.** A consumed row with no `approved_at` was
  denied. It answered `invalid_grant`, so the CLI's denial message never
  showed. No migration.
