# 3335 — web sign-in with SSO: decisions

detection_tier_actual: manual_review
detection_tier_target: unit

| Decision                                     | Choice                                                                                                  | Why                                                                                                                                                                        |
| -------------------------------------------- | ------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Where the flow finishes                      | atlas's existing `/auth/oidc/callback` sets `atlas_jwt`; the web app forwards the two OIDC paths        | Works both through the web proxy and behind an ingress that routes `/auth` to atlas. No second session mechanism: the same session row and token mint as password sign-in. |
| `/oauth/authorize` + `/oauth/callback`       | Not used                                                                                                | It needs a registered OAuth client per install, and nothing starts that flow from the web app.                                                                             |
| Tenant at the callback                       | The flow's tenant cookie, which the state HMAC covers                                                   | The registered redirect URI is fixed and carries no `tenant_id`. An explicit one is still checked against the flow.                                                        |
| Unknown person, several organisations        | Unchanged platform behaviour                                                                            | First sign-in creates an account with no roles; the tenant is chosen before sign-in.                                                                                       |
| Refusals                                     | A browser is redirected to `/login?error=`; API clients keep JSON                                       | The text is atlas's fixed message, never the IdP's.                                                                                                                        |
| Sign-in started by another site              | `Sec-Fetch-Site: cross-site` on `/auth/oidc/login` goes to `/login`; without the header the flow starts | A link elsewhere must not replace a person's session, which with several organisations could move them to another one. An IdP app tile points at `/login`.                 |
| `atlas_session` left after the token expires | Documented, not cleared                                                                                 | `/login` cannot name the session's tenant once the token is gone.                                                                                                          |
| No web token can be minted                   | A browser is refused before the IdP; API clients are unchanged                                          | Better than a silent return to `/login`.                                                                                                                                   |
| Sign out                                     | Also ends the `atlas_session` session through `/auth/logout`                                            | That cookie outlives the token. The IdP session is left alone.                                                                                                             |

Review before the first push found that the return-path check accepted a
backslash after a dot segment, which the redirect's path cleaning moved to the
front. The check now refuses any backslash.
