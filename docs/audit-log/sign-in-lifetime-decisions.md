# Sign-in lifetime and device approval

- **Sign-in ID defaults to the first token's `jti`.** Only a tenant switch writes
  `atlas:sign_in_id`, so the mint sites need no change and a token issued before
  the upgrade is linked to what it is switched into afterwards. A switch made
  before the upgrade is not linked; that pair expires within an hour.
- **Any successful revoke ends the sign-in**, the client-credentials path
  included (RFC 7009 section 2.1 allows revoking the grant).
- **Sign-in entries share `oauth_revoked_tokens`** under a `signin:` prefix. No
  migration.
- **Device approval requires `atlas:web_sign_in`** (#3230) instead of refusing
  tokens marked as device-grant: it fails closed for any token kind added later.
- **A device login approved from a web session is its own sign-in.** A password
  change ends it.
- **The audit log names an ended sign-in** in a second
  `oauth_revocation_events` row, `jti = signin:<id>`, with the same
  `revoked_at` as the presented token's row. No migration.
- **Rolling upgrade:** a replica still on the old version ignores sign-in entries.

detection_tier_actual: manual_review
detection_tier_target: integration
