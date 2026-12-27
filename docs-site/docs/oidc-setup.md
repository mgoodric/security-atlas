# Connect an external identity provider (OIDC)

<!-- prettier-ignore-start -->
!!! info "What you'll learn"

    - Where the IdP configuration actually lives (per-tenant, in the database — not environment variables)
    - The five fields you gather from your IdP and where each one lands
    - How to validate the issuer with a server-side preflight before saving
    - Per-IdP notes for Okta, Entra ID (Azure AD), and Keycloak
    - The security rules that keep the redirect URI and client secret safe
<!-- prettier-ignore-end -->

security-atlas is an **OIDC relying party** — it authenticates a human
against an external identity provider and then mints its own atlas token.
It is never an identity provider itself. The architecture (RP authenticates
the human; the atlas authorization server mints the atlas JWT) is described
in [ADR-0003](https://github.com/mgoodric/security-atlas/blob/main/docs/adr/0003-oauth-authorization-server.md).

This guide is for an operator connecting an IdP — Okta, Entra ID (Azure AD),
or Keycloak — to a **running** deployment. If you have not brought the
platform up yet, start with the [install guide](install.md): first sign-in
is **local mode** and needs no IdP. Connecting an IdP is an additive step
you take later (see [Local mode stays available](#local-mode-stays-available)).

## Where the configuration lives

The IdP configuration is **per tenant** and stored **in the database**, in
the `oidc_idp_configs` table. You set it through the admin SSO surface:

- the web UI at **`/admin/sso`**, or
- the API: **`PATCH /v1/admin/sso`**.

Both require an **admin** of the tenant you are configuring, signed in to the
web app. To call the API, use the token of a password or single-sign-on login:
a command-line login or a machine client is refused (403
`web_sign_in_required`).

<!-- prettier-ignore-start -->
!!! warning "There is no `OIDC_ISSUER_URL` environment variable"

    The IdP issuer, client ID, client secret, and redirect URI are **not**
    environment variables and do **not** belong in `.env`,
    `docker-compose.yml`, or any committed file. They are tenant-scoped
    database rows written through the admin surface above. (The unrelated
    `ATLAS_ISSUER_URL` env var sets the atlas authorization server's own
    issuer identity — a different value; do not confuse the two.)
<!-- prettier-ignore-end -->

The platform surfaces **one primary IdP per tenant** (the row is keyed by
`name = "primary"`). Multi-IdP federation, SCIM provisioning, and
group-to-role mapping are not part of this surface today — see
[Out of scope](#out-of-scope-future-work).

## The five fields you gather

You collect five values from your IdP. Each maps to a field on the admin SSO
request and a column on `oidc_idp_configs`:

| You gather            | Admin SSO field (`PATCH /v1/admin/sso`) | `oidc_idp_configs` column | Notes                                                             |
| --------------------- | --------------------------------------- | ------------------------- | ----------------------------------------------------------------- |
| Issuer URL            | `issuer_url`                            | `issuer_url`              | The base from which `/.well-known/openid-configuration` resolves. |
| Client ID             | `client_id`                             | `client_id`               | The opaque identifier the IdP issues for the atlas application.   |
| Client secret         | `client_secret`                         | `client_secret_enc`       | Write-only; stored encrypted at rest; never returned by a read.   |
| Redirect URI          | `redirect_url`                          | `redirect_url`            | Exact-match, own-origin, atlas callback path (see below).         |
| Allowed email domains | `allowed_email_domains`                 | `allowed_email_domains`   | List of domains permitted to sign in; the principal restriction.  |

`GET /v1/admin/sso` returns the saved configuration **without** the client
secret — the secret is write-only and is never read back onto the wire.

### The redirect URI

The redirect URI is the single most security-sensitive value here. The
platform's OAuth callback handler is registered at exactly one path:

```text
/auth/oidc/callback
```

So the redirect URI you register at the IdP and store in `redirect_url` must
be your deployment's own origin followed by that path, for example:

```text
https://atlas.example.com/auth/oidc/callback
```

<!-- prettier-ignore-start -->
!!! danger "Redirect URI: exact-match, own-origin, no wildcards"

    Register the redirect URI at your IdP as an **exact string match** to
    the value above. Do **not** use a wildcard (`https://atlas.example.com/*`),
    do **not** point it at any host other than your own deployment, and do
    **not** add a foreign or attacker-controllable host to the IdP's allowed
    redirect list. A permissive redirect URI is an open-redirect / token-
    interception surface; exact-match own-origin closes it. The callback
    path is fixed at `/auth/oidc/callback` — the only legitimate redirect
    target.
<!-- prettier-ignore-end -->

### The client secret

The client secret is the sensitive credential in this flow.

<!-- prettier-ignore-start -->
!!! danger "Never commit or log the client secret"

    Enter the client secret **only** through the admin surface (the
    `/admin/sso` form's write-only field, or the `client_secret` field of
    `PATCH /v1/admin/sso`). It is stored **encrypted at rest** in
    `client_secret_enc` and is never returned by `GET /v1/admin/sso`. Do
    **not** place it in `.env`, `docker-compose.yml`, a Helm `values.yaml`,
    any committed file, or any log line. The admin form's secret field is a
    write-only password input; leaving it **blank** on a later save keeps the
    existing secret unchanged.
<!-- prettier-ignore-end -->

The server seals the client secret with a key you set once per deployment,
`ATLAS_OIDC_SECRET_KEY`: base64 of 32 random bytes, the same on every replica.

```sh
openssl rand -base64 32
```

- **docker-compose:** set `ATLAS_OIDC_SECRET_KEY` in `.env` (see
  `deploy/docker/.env.example`). The Compose files pass the value, not
  `ATLAS_OIDC_SECRET_KEY_FILE`.
- **Helm:** pre-create a Secret holding the key and set
  `oidc.secretKey.existingSecret`. The chart mounts it read-only and sets
  `ATLAS_OIDC_SECRET_KEY_FILE` (see the chart README, "The OIDC client-secret
  key").

Without the key, the SSO form cannot save a client secret and sign-in through
a saved configuration is refused; local login still works. A key that is set
but malformed stops the server at boot. Changing the key means entering the
client secret again.

### Allowed email domains

`allowed_email_domains` is the principal restriction: which IdP-authenticated
users may actually sign in. When the list is non-empty, the relying party
admits a user only if their verified email ends with `@<domain>` for one of
the listed domains (case-insensitive). When the list is empty, **any** user
your IdP authenticates is admitted.

<!-- prettier-ignore-start -->
!!! tip "Set `allowed_email_domains`"

    Set this to the domain(s) your workforce uses (for example
    `example.com`). Leaving it empty means every account your IdP can
    authenticate — including guest or consumer accounts in a multi-tenant
    IdP — can sign in to your deployment. The admin form takes a
    comma-separated list; the API takes a JSON array of strings.
<!-- prettier-ignore-end -->

### Linking users that SCIM provisioned

If you also provision users through SCIM, a user's first OIDC sign-in
**links** to the user SCIM created, matched by email (case-insensitive),
instead of creating a second account. From then on that IdP identity signs in
as that user, and each link is written to the audit log.

SCIM can deactivate and reactivate any account in the tenant, but it cannot
change the address of an account it did not create, or of one that holds the
`admin` or `super_admin` role. Such a request answers 403 and none of it is
applied, unless it sets `active` to `false`: then the account is deactivated,
the rest is applied, the address stays and the answer is 200 with the stored
`userName`. A request that gives no name then keeps the stored name too. A
`PUT` must carry `userName` (400 without it) unless it sets `active` to `false`,
and one without `active` leaves the account active or deactivated as it was. A
`PUT` that renames to an address another account has answers 409.

SCIM groups change mapped roles on every account in the tenant, including
accounts SCIM did not create. A group mapped to `admin` therefore lets whoever
controls group membership in your IdP make any of those accounts a tenant
admin, and remove that role again. Map a group to `admin` only if you trust the
IdP that far. SCIM groups never grant `super_admin`.

A link is made only when all of these hold:

- the SCIM user has not signed in through an IdP before;
- the account has no local password and no super-admin grant (local accounts
  are never claimed through an IdP; see
  [Local mode stays available](#local-mode-stays-available));
- the IdP vouches for the email (below).

By default the IdP must send `email_verified: true` in the ID token. Some IdPs
never send that claim. For those, turn on **Link SCIM users when the IdP does
not report email_verified** in the admin form (API field
`trust_unverified_email_for_link`, default `false`). With it on, a missing
claim links too; an IdP that says `email_verified: false` is still refused. A
sign-in that is refused gets the same "invalid credentials" response as any
failed sign-in.

The setting also changes [allowed email domains](#allowed-email-domains):
with it on, an email whose ID token carries no `email_verified` claim counts
as verified for the domain check too, so the IdP alone vouches that the
address is the user's. Turn it on only for an IdP you trust to send real
addresses.

<!-- prettier-ignore-start -->
!!! warning "One IdP per tenant when you use SCIM"

    SCIM credentials are not tied to a particular IdP, so any OIDC IdP
    configured for the tenant can claim a SCIM user by email on that user's
    first sign-in. Configure a single OIDC IdP for a tenant that uses SCIM.
<!-- prettier-ignore-end -->

## Step 1 — preflight the issuer

Before saving, validate that the issuer is reachable and serves a discovery
document. The admin surface exposes a server-side check:

```text
POST /v1/admin/sso/preflight
{ "issuer_url": "https://idp.example.com" }
```

The server fetches `https://idp.example.com/.well-known/openid-configuration`
and returns the endpoints it parsed:

```json
{
  "issuer": "https://idp.example.com",
  "authorization_endpoint": "https://idp.example.com/authorize",
  "token_endpoint": "https://idp.example.com/token",
  "jwks_uri": "https://idp.example.com/jwks"
}
```

The same check is available as a button on the `/admin/sso` page ("Run
preflight").

<!-- prettier-ignore-start -->
!!! note "Preflight constraints"

    The preflight fetch requires an **`https`** issuer and rejects raw IP
    addresses and hosts that resolve to loopback or private (RFC1918) ranges
    — an SSRF defense. The issuer must therefore be reachable from the atlas
    host over the public network (or your deployment's resolvable internal
    DNS, as long as it is not a private-range address). The response body is
    size-capped and the request times out after a few seconds.
<!-- prettier-ignore-end -->

## Step 2 — register the application at your IdP

Create an OIDC application (web / confidential client) at your IdP, set the
redirect URI to `https://<your-deployment>/auth/oidc/callback`, and collect
the issuer URL, client ID, and client secret. The atlas relying party
requests the `openid`, `email`, and `profile` scopes, so make sure the
application is allowed to release them.

Per-IdP specifics follow.

=== "Okta"

    - **Application type:** OIDC → Web Application.
    - **Sign-in redirect URI:** `https://<your-deployment>/auth/oidc/callback`
      (exact match).
    - **Issuer URL:** the Okta org URL `https://<your-org>.okta.com`, or, if
      you use a custom authorization server, the per-server form
      `https://<your-org>.okta.com/oauth2/<auth-server-id>`. Confirm with
      preflight — the issuer in the discovery document must match.
    - **Client ID / client secret:** shown on the application's **General**
      tab after creation. The secret is the value you paste into the
      write-only secret field.
    - **Allowed grant types:** Authorization Code (the platform uses code +
      PKCE).

=== "Entra ID (Azure AD)"

    - **Register** an application under **Microsoft Entra ID → App
      registrations**.
    - **Redirect URI:** platform type **Web**, value
      `https://<your-deployment>/auth/oidc/callback` (exact match).
    - **Issuer URL:** the v2.0 issuer
      `https://login.microsoftonline.com/<tenant-id>/v2.0` (the discovery
      document lives at `.../v2.0/.well-known/openid-configuration`). Use
      preflight to confirm.
    - **Client ID:** the **Application (client) ID** on the app's Overview
      page.
    - **Client secret:** create one under **Certificates & secrets → Client
      secrets**; copy the secret **value** (not the secret ID) immediately,
      as it is shown only once.
    - **SCIM users:** Entra ID does not send `email_verified` in its ID
      tokens, so if Entra also provisions your users through SCIM, turn on
      **Link SCIM users when the IdP does not report email_verified** (see
      [Linking users that SCIM provisioned](#linking-users-that-scim-provisioned)).
      Without it, those users' first sign-in is refused.

=== "Keycloak"

    - **Create a client** in your realm with **Client authentication** on
      (a confidential client).
    - **Valid redirect URIs:** `https://<your-deployment>/auth/oidc/callback`
      (exact match — avoid the trailing `*` Keycloak offers as a convenience).
    - **Issuer URL:** the realm URL `https://<keycloak-host>/realms/<realm>`
      (discovery at `.../realms/<realm>/.well-known/openid-configuration`).
      Confirm with preflight.
    - **Client ID:** the client ID you chose on creation.
    - **Client secret:** the **Credentials** tab of the client, once **Client
      authentication** is enabled.

## Step 3 — save the configuration

Enter the five values through the `/admin/sso` form (or `PATCH
/v1/admin/sso`) and save. On the first save the client secret is required;
on later saves you may leave the secret field blank to keep the stored
secret unchanged. `trust_unverified_email_for_link` is optional; a save that
omits it sets it back to `false`.

A `PATCH /v1/admin/sso` body looks like this (all values are placeholders —
substitute your own):

```json
{
  "issuer_url": "https://idp.example.com",
  "client_id": "atlas-client-id-placeholder",
  "client_secret": "REPLACE-WITH-YOUR-IDP-CLIENT-SECRET",
  "redirect_url": "https://atlas.example.com/auth/oidc/callback",
  "allowed_email_domains": ["example.com"],
  "trust_unverified_email_for_link": false
}
```

## Step 4 — sign in through the IdP

Open the web app's sign-in page. Once a primary IdP is saved it has a
**Single sign-on** card with a **Continue with SSO** button. On an install
with several tenants the card also asks for the organisation's tenant ID.

The button starts the flow at `/auth/oidc/login`, the IdP sends the browser
back to `/auth/oidc/callback`, and the callback signs the person in to the web
app and returns them to the page they were headed for. The web app forwards
those two paths to atlas, so the redirect URI you register is the address
people use for the web app:

```text
https://atlas.example.com/auth/oidc/callback
```

A sign-in that another site starts at `/auth/oidc/login` goes to the sign-in
page instead. The page returns the person afterwards only if they were on the
way to [`/oauth/authorize`](oauth-grants.md#signing-in-to-an-app). If your IdP has an app tile or an "initiate login URI" for this
application, give it the address of that page, `https://atlas.example.com/login`.
Browsers send the header atlas reads for this (`Sec-Fetch-Site`) only to HTTPS
addresses and localhost.

A reverse proxy that routes `/auth` straight to atlas (the Helm ingress does)
works the same way, as long as it is the same host as the web app.

The card appears only when a sign-in through it can finish:

- a primary IdP is saved;
- `ATLAS_OIDC_SECRET_KEY` (or, outside Compose, `_FILE`) is set;
- `ATLAS_ISSUER_URL` is set, so atlas can mint the web sign-in (the shipped
  Compose file and Helm chart set it);
- `ATLAS_OIDC_LOCAL_MODE` is not `true`.

Behind TLS, also set `ATLAS_SECURE_COOKIES=true`, which marks the session
cookies `Secure`.

### Accounts and roles

The account is found by the IdP's issuer and subject, not by email address. A
person signing in for the first time gets an account with no roles, unless
[group-to-role mapping](#out-of-scope-future-work) gives them some or they are
[linked to a SCIM user](#linking-users-that-scim-provisioned). An admin grants
roles under **Admin → Users**; the person signs out and in again to pick them
up. The session
in the web app lasts one hour, as after a password sign-in, and **Sign out**
ends it in atlas. It does not sign the person out of the IdP.

A password or SSO sign-in also sets atlas's own `atlas_session` cookie, which
lasts seven days. **Sign out** ends that session too. A web session left to expire does
not: the sign-in page cannot end it. End it from **Settings → Active sessions** after
signing in again, or clear the browser's cookies; on a shared computer, sign
out before leaving.

The flow uses **state** (CSRF defense), **PKCE** (code-interception defense),
and a per-flow **nonce** (ID-token-replay defense), all enforced by atlas. A
user whose email is outside `allowed_email_domains` is rejected at the
callback. A refused sign-in returns to the sign-in page with the reason.

Refused sign-ins are recorded in atlas's server log, which distinguishes a
state/CSRF mismatch from an ID-token-replay attempt.

## Local mode stays available

Connecting an IdP is **additive**. The local default user created at first
boot (the `ATLAS_DEFAULT_USER_EMAIL` / `ATLAS_DEFAULT_USER_PASSWORD` account
from the [install guide](install.md)) continues to work after you configure
OIDC. Configuring an IdP does not disable local sign-in unless you choose to
remove the local account yourself. An IdP sign-in never takes over an account
that has a local password or a super-admin grant, even when the email matches;
that sign-in is refused.

## Out of scope (future work)

These are not part of the **admin SSO surface** on this page today and are
noted here only so expectations are clear:

- **Multi-IdP federation** — this surface manages one primary IdP per tenant.

> **Shipped on a separate surface (not on this page).** SCIM provisioning and
> IdP-group-to-role mapping are available as of slices 508 / 509 / 733, exposed
> through the SCIM endpoints (`/scim/v2/Users`, `/scim/v2/Groups`) with a
> per-tenant SCIM credential rather than through this OIDC admin page:
>
> - **SCIM provisioning** — users (and groups) can be pushed from the IdP via
>   SCIM, in addition to just-in-time provisioning at first OIDC sign-in.
> - **Group-to-role mapping** — IdP group membership can map to atlas roles
>   (fail-closed: an unmapped group grants nothing; manual role grants are
>   preserved across re-derivation).

## See also

- [Install guide](install.md) — local-mode first boot.
- [ADR-0003 — OAuth authorization server](https://github.com/mgoodric/security-atlas/blob/main/docs/adr/0003-oauth-authorization-server.md)
  — the relying-party plus authorization-server architecture.
