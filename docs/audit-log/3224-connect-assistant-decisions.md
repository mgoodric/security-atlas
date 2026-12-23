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
which web cannot know. Atlas already trusts web's vetted `X-Forwarded-For`
(#2040), so the exchange's per-address limit still counts each client.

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

## D6. An admin key is offered, with a warning

It can call `confirm_write` and so approve the assistant's own proposals.
#3230 removes that; until it lands the card and the guide warn.
