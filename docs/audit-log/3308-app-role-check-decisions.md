# 3308 - the server validates the application connection

detection_tier_actual: manual_review
detection_tier_target: integration

## Decisions

- **D1. Ask the database, not the DSN.** The check reads `current_user`,
  `rolsuper` and `rolbypassrls`. Role membership is not tested: `atlas_app` is
  a member of the BYPASSRLS `atlas_service_account` by design.
- **D2. The name must be `atlas_app`.** The migrations grant to it by name and
  the install guides describe it. A custom Helm `postgres.appUser` is now
  refused; the chart docs say so.
- **D3. The check is fatal only on a successful query with a wrong answer.** A
  connection or login error leaves it asking every 2 s for as long as the
  process runs. The process itself runs on only if the rest of boot succeeds:
  with `DATABASE_URL` set a refused app login is retried; without it, or with
  the database unreachable, loading stored credentials exits, as on `main`.
- **D4. One attempt at boot, then a background loop**, so boot timing stays as
  it was.
- **D5. No opt-out variable.** Nothing in CI or the test setups boots the
  server binary as another role. CI's `DATABASE_URL` stays the superuser.
- **D6. `just db-up` gives `atlas_migrate` a local-only password** and creates
  the roles at cluster init, as the compose bundle does.
- **D7. The Watchtower example creates roles in a one-shot**, because the file
  is copied alone and cannot bind-mount `01-roles.sql`.

## Found, not changed

- With the database down at start the server exits while loading stored
  credentials, on `main` as on this branch, and relies on the restart policy.
- Watchtower skips exited containers unless `WATCHTOWER_INCLUDE_STOPPED` is set
  (its arguments documentation; not exercised here). The guides and compose
  comments that said it advances `atlas-migrate` with the server are corrected.
