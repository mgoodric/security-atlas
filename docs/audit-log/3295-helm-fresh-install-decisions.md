# 3295: a fresh install of the Helm chart

`detection_tier_actual`: manual_review (a hand-run kind install, then reading).
`detection_tier_target`: integration. Nothing installed the chart; CI only
rendered it. `scripts/test-helm-kind.sh` is now that tier.

## Decided by the dispatcher

- Default `appVersion` is the next release, rewritten by release-please. No
  published release works with the chart. Nothing depends on the major being 3.
- One replica keeps its signing key on a PVC; several need the operator's
  Secret, and the chart refuses to render without it.

## Decided while building

| Decision                                                                                     | Why                                                                                                                                                                                                                                                                                           |
| -------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Bucket creation moved from a post-install Job to an atlas init container                     | atlas exits without the bucket (#1928), so `helm install --wait` waited on a hook that waits on atlas.                                                                                                                                                                                        |
| The migration Job has its own hook Secret                                                    | A pre-install hook cannot read the release's Secret. Making that Secret a hook would drop it from the release.                                                                                                                                                                                |
| `maxSurge: 0` rather than `Recreate` for the key PVC                                         | Same effect, and an upgrade from the old Deployment cannot patch the strategy type cleanly.                                                                                                                                                                                                   |
| Autoscalers are found with `lookup`                                                          | The chart ships none. `lookup` is empty under `helm template` and `--dry-run`.                                                                                                                                                                                                                |
| The container user is a per-component value                                                  | `runAsNonRoot` stays on; `null` clears the user for platforms that assign one.                                                                                                                                                                                                                |
| Token rate limit 600 a minute, as in Compose                                                 | The first bootstrap attempt got 429 after about 60 bundles.                                                                                                                                                                                                                                   |
| web listens on `::`                                                                          | It bound the pod's hostname only, so the documented `port-forward` was refused. `::` also serves IPv6-only clusters, and `peer-chain.cjs` unwraps `::ffff:` addresses, so the trusted-proxy match is unchanged. A node with IPv6 off in the kernel sets `HOSTNAME=0.0.0.0` in `web.extraEnv`. |
| Default credentials are generated when unset and kept on upgrade; the placeholder is refused | Refusal changes nothing in the cluster, so it cannot lock out an existing user. Replacing would rotate a token in use and leave the Secret disagreeing with the seeded account.                                                                                                               |
| atlas restarts when `secrets.*` or `postgres.*` values change                                | The server reads them at boot. The checksum is over `BEARER_HASH_KEY`, generated once per render, and the values; not over the rendered Secret, which is random until it exists and would restart atlas on the first upgrade.                                                                 |
| No init container that waits for NATS                                                        | On a plain install atlas can start before the NATS Service name resolves, exit and be restarted (seen: up to 2 restarts). Kubernetes retries it and the install completes.                                                                                                                    |
| `ATLAS_PUBLIC_BASE_URL` left unset                                                           | Not needed to install. Set it through `atlas.extraEnv` for CLI login and notification links.                                                                                                                                                                                                  |

## Left open

Each `helm upgrade` issues another bootstrap OAuth client (`-retry-<time>`),
because the Job has no volume to keep the credentials on. Compose keeps them.
