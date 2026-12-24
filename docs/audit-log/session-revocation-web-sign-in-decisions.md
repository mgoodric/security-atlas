# Session revocation and the web sign-in rule

The rule itself is [ADR 0030](../adr/0030-local-password-change-and-reset.md) §9 and §10.

- **Token IDs are recorded on the session row**, one per mint, not one sign-in ID
  per session. Signing out revokes a token and leaves the session, so a shared ID
  would refuse every later token of that session.
- **A code is redeemed only if its live session can record the token.** A code
  naming no session is refused. The row lock orders a redemption against a revoke.
  A code overtaken by a password reset now gets `invalid_grant`, where it used to
  get a token that was already dead.
- **Ending an already-ended session is a 204**, so a revoke that failed between
  the session row and the revocation list can be retried.
- **Signing out others keeps the token that asked, not its whole sign-in.** A
  switched-tenant token survives; the token it was switched from does not.
- **Sessions are looked up in the home tenant** after a tenant switch.
- **Single-session revoke is gated like "sign out others"**, or a command-line
  token could end them one at a time.
- **Bootstrap reset stays open** to a command-line super admin: it is a lockout
  recovery route, and admin API keys reach it over gRPC regardless.
- **Rolling upgrade:** old replicas record no token IDs, so they are stopped first.
- **Demoting a super admin, module access and audit-period auditors are gated.**
  `websignin_writes.golden` classifies every privileged write.
  `PATCH /v1/tenants/{id}` stays open, except a change to `allow_self_approval`
  (it switches off the second-person rule), setting `bundle_gate_mode` to
  `advisory` (failing tests are accepted) and changing it from
  `mandatory_tests` (controls with no tests are accepted, so failing tests can
  be removed instead). Those checks are in the handler, because they depend on
  the body and the stored value.
  `PUT /v1/admin/llm-routing` is gated; `DELETE` reverts to the local model and
  stays open.
- **`POST /auth/logout` with no tenant to go on is a 400 that keeps the cookie.**
  The cookie alone cannot pass row-level security, and reading `sessions` across
  tenants for it was not worth a new bypass.
- **An expired session is left unlisted** (a limit, ADR 0030 §10): listing it
  would change what the Settings page calls an active session.

detection_tier_actual: manual_review
detection_tier_target: integration
