# Authorization-code redemption: check and limit

| Decision                                          | Reason                                                                                                                         |
| ------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| Cap concurrent code lookups; no per-address limit | Where all clients share one address, a per-address allowance lets one sender refuse every sign-in.                             |
| Cap is half the database pool                     | Lookups cannot take every connection, and no setting is needed.                                                                |
| Wait 5s for a place, 2s per lookup                | Longer than one lookup, much shorter than a code's lifetime. Waiters are served in arrival order.                              |
| 503 `temporarily_unavailable` with `Retry-After`  | The condition is server-wide, not the caller's rate.                                                                           |
| A started lookup ignores a hang-up                | Cancelling a query closes its connection; the timeout already bounds it.                                                       |
| Check the code's shape only, not `code_verifier`  | The code is the only request value sent to the database. Enforcing RFC 7636 verifier rules would change what clients may send. |
| Warn at most once a minute when turning away      | An operator can see a flood or a slow database without a line per request.                                                     |

Accepted: a flood arriving faster than the cap can look codes up still turns
some sign-ins away. A lookup
that times out during commit may have used the code; it is never redeemed
twice. The cap is per process.

- detection_tier_actual: manual_review
- detection_tier_target: unit
