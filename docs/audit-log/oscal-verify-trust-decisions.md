# `oscal verify`: who is trusted

- Without a key, or both an identity and an issuer, verify exits non-zero. A
  script reads the exit status, so "OK, compare this yourself" reads as
  success. `--skip-signer-check` is for checking one's own export, and its
  output still says the signer was not checked. 3.0.0 is a major release, so
  the break is acceptable.
- A `cosign-kms` bundle needs `--key`. Its reference picks the server, account
  and key that the caller's cloud credentials are used on.
- `ATLAS_COSIGN_KMS_REF` is the signer's setting and is not read by verify.
- An expected key, identity or issuer is enforced against every signing mode,
  so relabelling the mode does not get round it.
- `rekor_log_index` is neither signed nor checked; the guide lists it with the
  other unsigned fields.

detection_tier_actual: manual_review
detection_tier_target: unit
