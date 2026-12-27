# 3519: a signed-out person at `/oauth/authorize` gets to sign-in and back

detection_tier_actual: manual_review
detection_tier_target: playwright

No test drove `/oauth/authorize` signed out through the web app, so nothing
showed that the sign-in it pointed at could not finish.

| Decision                                                                             | Why                                                                                                                                               |
| ------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| Authorize redirects to `/login?from=…`, not `/auth/oidc/login`                       | One entry for password-only and SSO installs, and the sign-in page is where `from` already works.                                                 |
| The resolved `tenant_id` is added to the request carried back when it named none     | A sign-in must be in that tenant, and `from` survives a refused attempt.                                                                          |
| Password sign-in relays `atlas_session` to the browser, always                       | Authorize reads only that cookie. Relaying on every sign-in keeps it the cookie of whoever signed in last.                                        |
| A pasted-token sign-in drops `atlas_session`                                         | It has no atlas session of its own.                                                                                                               |
| The sign-in page shows the form, signed in or not, when `from` is authorize          | A web token without a usable `atlas_session` would otherwise bounce between the two forever.                                                      |
| A password sign-in reaches authorize through `/login/continue`                       | Next fetches a server action's redirect target on the server and follows redirects, which would request a code there and call the app's callback. |
| Only `/oauth/authorize` is carried across a cross-site arrival at `/auth/oidc/login` | The ticket asks for the way back to the app only.                                                                                                 |
| No Helm ingress change                                                               | `/` already reaches web, which now forwards the path. An `/oauth` prefix would take web pages from it.                                            |
| The 2048-byte limit on a return path stays                                           | A longer request still works for someone signed in; signed out, they reach the sign-in page without the way back.                                 |
