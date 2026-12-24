# 3419: install.sh verifies the Sigstore bundle

detection_tier_actual: integration
detection_tier_target: integration

Found while writing the test: `verify_sha256` assigned a global `checksums`, so
the signature URLs built after it held a temp path. `VERIFY=cosign` would have
failed even while releases published `.sig` and `.pem`. No test ran that path.

## Decisions

| Decision                                               | Why                                                                                                   |
| ------------------------------------------------------ | ----------------------------------------------------------------------------------------------------- |
| No fallback for releases without a bundle              | The ticket wants a missing bundle to install nothing.                                                 |
| The test lives in `internal/oscal/cosign`, not in bash | CI runs that package with the pinned cosign; nothing in CI runs `scripts/install_test.sh`.            |
| A cosign shim swaps the identity flags for a local key | Keyless signing cannot run in a test, and a test-only key setting in the installer would be a bypass. |
