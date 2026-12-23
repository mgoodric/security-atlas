# #3224 decisions: connect an AI assistant from Settings

detection_tier_actual: integration
detection_tier_target: integration

Found while building: a `viewer` key is refused four of the thirteen read
tools. That is the platform's viewer role, not a defect in the key; the guide
and the card say so.

## D1. The default stays `viewer`

It is the least access that still answers the questions the guide opens with
(failing controls, stale evidence by control, risks, needs attention,
posture). Measured with a key per role: `viewer` is refused `list_evidence`,
`list_audit_periods`, `list_exceptions` and `list_action_plans`; `auditor` and
`control_owner` are refused more; `grc_engineer` and `admin` none. No role was
widened. Default expiry is 30 days of the 7, 30 or 90 offered.

## D2. Web forwards `POST /oauth/token`

The browser only knows the web address. Web already forwards `/v1`, so it now
forwards this one `/oauth/*` path too, and the copied configuration uses the
page's own address. Without it the configuration would need the API port,
which web cannot know.

The exchange's per-address limit (30 a minute) counts each client only where
atlas trusts web's vetted `X-Forwarded-For`: the self-host bundle names web in
`TRUSTED_PROXY_CIDRS` (#2040), Helm does when its trusted-proxy value is set,
and `docker-compose.edge.yml` does not, so there the limit is shared by
everything behind web.

## D3. Claude Code reads the key from a file

`claude mcp add --env KEY=value` puts the key in that command's arguments and
in shell history. The card instead saves it to a 0600 file at a silent prompt
and passes `--api-key-file`. Claude Desktop's configuration is itself a file,
so it carries `ATLAS_API_KEY` in `env`.

## D4. The list is every personal key

A key made with `curl` for a script and a key made for an assistant are the
same object (`purpose = 'api-access'`). The card lists both and says so; no
column was added to tell them apart.

## D5. When `atlas-mcp` exchanges

On first use, not at startup, so a bad key is a tool error the assistant can
read. It renews a minute before expiry, and retries one 401 with a new token.
`TokenEndpointConfig.APIKeyTokenLifetime` exists so a test can watch a real
token expire; nothing in production sets it and no env var reaches it.

## D6. Settings offers no `admin` key

An assistant holding one can call `confirm_write` and approve its own
proposals, which #3230 removes. The menu leaves `admin` out. The server still
issues one to an admin who asks: D4 makes an assistant's key and a script's key
the same object, so refusing it would also refuse #3223's script keys. #3230
can decide otherwise.

## D7. Web forwards from `proxy.ts`, at runtime (#2024)

For #2024: detection_tier_actual `manual_review` (the stock-install run of the
guide), detection_tier_target `integration` (the bundle test, which now
checks it).

A stock install answered 500 on every forwarded path: `rewrites()` in
`next.config.ts` is evaluated by `next build`, which ran without
`ATLAS_HTTP_URL`. The dispatcher approved fixing it here. `proxy.ts` now
returns `NextResponse.rewrite()` to `ATLAS_HTTP_URL`, which goes through the
same Next proxy as before, so no fetch handler rebuilds bodies or headers.

- Unset, the target is `http://localhost:8080`, in production too, for a
  native install on one host. The build-time warning is gone.
- Next copies the target onto the response as `x-middleware-rewrite`.
  `proxy.ts` cannot remove it without cancelling the rewrite, so
  `peer-chain.cjs` drops it. `next dev` does not load that file.
- Web adds no hardening headers to forwarded responses, as before.

Compared with main's image against a stand-in atlas: responses were identical.
Requests differ in that main copied web's five hardening headers onto the
request to atlas, which no longer happens (and `X-Forwarded-Port`, which
differed only because the two containers listened on different ports). Two
limits are unchanged: Next gives up on atlas after 30 seconds, and a body over
10 MB is truncated and answers 500.

## D8. Web forwards `/metrics` only when told to

`/metrics` asks for no sign-in, and a deployment that keeps atlas private
would have exposed it through web once #2024 was fixed.
`WEB_FORWARD_METRICS=true` turns it on. This narrows #2024's expectation that
`/metrics` reaches atlas.
