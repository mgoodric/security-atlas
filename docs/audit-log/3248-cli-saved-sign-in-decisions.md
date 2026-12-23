# Decisions log — #3248: CLI commands use the sign-in `login` saves

- detection_tier_actual: manual_review
- detection_tier_target: unit

Ticket: security-atlas#3248. Slice 191 AC-23 said later commands read
`credentials.json`, and the `login` help said the same; no command did. No ADR
or decisions log chose otherwise: the #3232 log is silent on it, and its PR
(#3241) reported the gap as outside that ticket. So the code was fixed, not the
help text.

## D1 — Precedence

`--token`, then `SECURITY_ATLAS_TOKEN`, then the saved sign-in. The file is
read only when nothing explicit is set, so a bad or expired file never breaks
a script that passes its own token. `features` and `policy import` keep
`ATLAS_ADMIN_TOKEN` ahead of all three, as before.

## D2 — The saved token is bound to its issuer

It is sent only when the target's scheme, host and port equal the issuer's.
Without this, `--endpoint` at any other server would hand that server a live
JWT, and the user would not have typed the token to notice. Cost: an install
whose issuer URL differs from the URL used for API calls (for example
`localhost` and `127.0.0.1`) has to use one spelling or pass `--token`.

The pin is in `cmdhttp.Guard`, which every CLI client wraps, so redirect hops
are checked too: Go's client keeps `Authorization` on a redirect to another
port or a subdomain. An explicit token keeps Go's redirect behaviour. A
command using the saved sign-in also says on stderr whose it is, because the
tenant is the one current for whoever approved the code, and nothing else
shows it. The claims in that line are read unverified, for display only.

## D3 — gRPC commands never use it

The gRPC auth interceptor resolves a bearer against the API-key stores only
(`internal/api/bearerauth.go`), so a JWT there can only fail. Those commands
say they need an API key. `credentials issue --reset-bootstrap` with a JWT goes
over HTTP and does use it.

## D4 — A loose file mode is refused, and `login` repairs it

The reader refuses a file with any group or other permission bit (not on
Windows, where the bits say nothing). The writer now creates a new file and
renames it over the old one, because `os.WriteFile` keeps an existing mode.

## Not done

The saved issuer is not used as a default for `--endpoint` or
`--http-endpoint`; the ticket is about the token.
