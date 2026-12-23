# 3245: gRPC admin and recovery revocation over UI-issued keys

## D1. api_keys is the record for every key that has a row

gRPC List, Rotate and Revoke go through `apikeystore.Store`, as the HTTP
admin API does. Only memory-only keys (the env and fixed bootstrap keys) stay
on the credstore path. A fallback on a memory miss was rejected: a
boot-loaded key revoked in the UI is still active in memory, and the
credstore rotate does not read the row, so it would mint a live successor to
a revoked key.

The credstore mutex used to serialize a gRPC rotate against another rotate or
a revoke. `apikeystore.Store.RotateWithGrace` now locks the predecessor row
(`GetAPIKeyByIDForUpdate`) for the same reason, which also covers the HTTP
rotate.

Consequences:

- gRPC Rotate keeps the server's rotation grace (1h by default), not the
  `apikeystore.Store` default of 7d that the HTTP rotate uses.
- A gRPC-rotated successor now keeps its predecessor's owner (`issued_by`,
  #2503). The credstore rotate dropped it.
- A gRPC-rotated key with an `api_keys` row now gets a `bearer.Generate`
  token with the production prefix, not bare hex.

gRPC Rotate refuses two kinds of key that have a row; both can still be
revoked. Another user's key, because the caller would receive a token that
acts as that user. A calendar feed token, because the feed reads only the
credstore's memory and the successor would not open it; refusing was chosen
over giving the feed a second lookup path.

## D2. Recovery revocation also scans api_keys

`credstore.RevokePurpose` reads `LoadActive` for matching keys it does not
hold. It runs only on reset-bootstrap and first sign-in, so an all-tenant scan
is acceptable and needs no new query. It scans after the in-memory revokes and
repeats until a scan finds nothing new, so a rotation that commits mid-revoke
is caught. If `DATABASE_URL` is unset the scan sees
no rows, the same limit the boot load has.

## D3. No rate limit on unknown gRPC tokens

Each lookup is now bounded at 2s. No rate limit is added:

- A UI-issued key also misses the in-memory store, so a limiter in front of
  the lookup would throttle real evidence pushes.
- A per-token limit does nothing against a caller who varies the token, and a
  per-address limit is shared by every connector behind one proxy.
- Generated tokens are random values of at least 160 bits (`bearer.SecretLen`; the
  credstore's are 256), so guessing is not the risk.

Each lookup is bounded at 2s. Limits on request volume belong at the ingress
and are not part of this change.

## D4. cmd/atlas ordering is checked from source

`main` cannot be called from a test, and the integration job runs
`./internal/...` only. `cmd/atlas/apikeystore_order_test.go` parses `main.go`
and checks that the two attach calls precede `srv.Run` and `srv.RunHTTP`. It
checks source order, not a running server.

## Detection tier

- detection_tier_actual: manual_review
- detection_tier_target: integration
