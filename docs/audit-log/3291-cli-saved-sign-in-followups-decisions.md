# Decisions log — #3291: follow-ups to the CLI saved sign-in

- detection_tier_actual: manual_review
- detection_tier_target: unit

Ticket: security-atlas#3291, the non-blocking findings of the second review of
PR #3272 (#3248).

## D1 — Only the issuer's origin is printed

The issuer is shown as scheme, host and port. `URL.Redacted()` would keep the
username and any query string. The cost: for an issuer under a path prefix, the
suggested `login` command lacks the path.

## D2 — A saved token that is not a JWT is refused, not sent over HTTP

`--reset-bootstrap` picks the transport by token shape. A saved sign-in that is
not a JWT is refused before anything is dialled: HTTP would only reject it, and
the message can say to sign in again.

## D3 — The notice fires when a connection is obtained

`cmdhttp.Guard` runs the callback from an `httptrace` `GotConn` hook, after the
origin checks. Printing before the round trip would still claim the sign-in was
used when the connection is refused.

## D4 — A refused redirect suggests neither a sign-in nor `--token`

The target is an address the server chose. `--token` follows redirects, so
suggesting it would send another credential there.
