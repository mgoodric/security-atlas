# #3230: AI proposals are confirmed only in the web app (decisions log)

Decided by Matt on 2026-12-22 (the ticket body). **Reverses D3 of
[`3031-grc-engineer-mcp-proposals-decisions.md`](3031-grc-engineer-mcp-proposals-decisions.md)**,
which let the holder of the filing credential confirm through `confirm_write`.

- detection_tier_actual: integration
- detection_tier_target: integration

## D1: A signed claim marks a web sign-in

`atlas:web_sign_in` is set by the local password login and by
`authorization_code` redemption (a code is only issued to a browser session).
The JWT tenant switch copies it and never sets it. Device login, client
credentials and the API-key exchange do not set it. The check is positive: a
token without the claim is refused, so tokens issued before the upgrade are
refused. `atlas:idp_issuer` was not usable: it is empty for a local login and
arbitrary for SSO.

## D2: One gate, ahead of authorization

`internal/api/websignin_gate.go` runs before the OPA layer, so a refused caller
is told to use the web app whatever its roles. #3329 extends the same rule to
the other AI-draft, mapping, import and remap approvals by adding routes to
`webSignInOnly`. Those approvals are unchanged here (dispatcher's call).

## D3: `review_version` is required

Its only caller without one was `confirm_write`. Without it an approval applied
over whatever the records held at that moment (dispatcher's call, from the
review of #3296).

## D4: The link is made by the platform

`atlas-mcp` knows only the API address, so the filing response carries
`approval_url`, built from `ATLAS_PUBLIC_BASE_URL` (a bare path without it).

## D5: `/oauth/authorize` is repaired in a later change

Code redemption is marked and tested by writing the code to the store. The web
app has no SSO sign-in path, so local password sign-in is what confirms there.

## Accepted limits

- A person who gives an assistant their browser session, or their password,
  cannot be detected. The documentation says not to.
- An operator with database access can register a redirect URI for any OAuth
  client (`atlas-cli oauth add-redirect-uri`). Tokens that client gets from a
  browser session count as web sign-ins.
