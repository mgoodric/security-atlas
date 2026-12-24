# 3375 — locked-out operator guidance

- detection_tier_actual: manual_review
- detection_tier_target: integration

## Decisions

- D1. `/login` judges a pasted token by the answer to `mark-first-signin`,
  not by its shape alone: 401, or 403 for a non-JWT (a policy-sync key),
  means no cookie and a message. A network or server error still signs in,
  as before. What the API accepts is unchanged.
- D2. The first-install card leads with the seeded email and password. The
  bootstrap token is no longer named as a sign-in.
- D3. v2.1.0 has no supported password reset: nothing at that tag updates
  `local_credentials`. The docs say to use the first-start password, SSO, or
  upgrade to 3.0.0. No hand-written SQL, and no newer CLI against an older
  database (neither is tested).
- D4. The card's help link pointed at `/docs/...`, which the web app does not
  serve. It now points at the published docs site.
