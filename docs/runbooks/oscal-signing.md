# Runbook — OSCAL export-bundle signing modes

This runbook covers how security-atlas signs the OSCAL audit-export
bundle, how to choose a signing mode, how to configure each, and how an
auditor verifies a bundle. There are three modes: `embedded-ed25519`,
`cosign-kms` and the opt-in `cosign-keyless` (an operator-run private Fulcio
and Rekor).

> Design authority: [ADR-0010](../adr/0010-oscal-cosign-signing.md) and, for
> keyless, [ADR-0016](../adr/0016-oidc-identity-for-keyless-signing.md).
> Code: `internal/oscal/sign.go` (embedded); `internal/oscal/sign_cosign.go`
> (cosign-kms); `internal/oscal/sign_keyless.go` (cosign-keyless);
> `internal/oscal/cosign/` (the cosign subprocess);
> `cmd/atlas-cli/cmd_oscal_sign.go` (CLI).

> **Which signs what.** The server's export and `oscal-export` sign with
> `embedded-ed25519` only: the server with `OSCAL_SIGNING_KEY`, `oscal-export`
> with a new key on each run. The two cosign modes are applied to a bundle on
> disk with `atlas oscal sign`.

---

## What gets signed

When an operator or auditor exports a **frozen** AuditPeriod, atlas
assembles a bundle (`ssp.json`, `assessment-plan.json`,
`assessment-results.json`, `poam.json`, `manifest.json`) and signs a
**deterministic digest** of it:

- The digest is the sha256 over the sorted `filename:memberhash` lines of
  every member, plus a `freeze_revision:<n>:<revision_hash>` line when the
  manifest carries `freeze_revision` (every bundle exported since #1742).
  Each line is hashed with a trailing newline. The digest changes if
  **any** member's bytes change, or if the bundle is relabelled with
  another freeze revision, so a post-export tamper is detected on
  verification. Envelope labels (`audit_period_id`, `frozen_at`,
  `generated_at`, `requested_by`, `amend_reason` and others) are not
  signed. The full list and the stock-tools script are in
  `docs-site/docs/audit/verify-export.md`.
- The signature is recorded in `manifest.json` under `signature`, which
  now carries a **`mode`** field (`embedded-ed25519`, `cosign-kms` or
  `cosign-keyless`) so a verifier knows which validation path to run.

The digest derivation is identical across modes — only **how the digest
is signed** differs.

---

## The three modes

| Mode               | Runtime dependency                 | Network                   | Identity anchor                  | Air-gap | Auditor verifies with                |
| ------------------ | ---------------------------------- | ------------------------- | -------------------------------- | ------- | ------------------------------------ |
| `embedded-ed25519` | none (Go binary only)              | none                      | raw public key in manifest       | YES     | `atlas oscal verify` (bespoke)       |
| `cosign-kms`       | `cosign` v3.1.7+ and a KMS         | KMS endpoint only         | the KMS key + its IAM policy     | no      | stock `cosign verify-blob`           |
| `cosign-keyless`   | `cosign` v3.1.7+, own Fulcio/Rekor | your Sigstore (and Rekor) | an OIDC identity in a short cert | no      | `atlas oscal verify` (runs `cosign`) |

`embedded-ed25519` and `cosign-kms` use no Fulcio, Rekor or OIDC identity, and
never upload to a transparency log. `cosign-keyless` uses all three, and only
ever against a Sigstore that you run, never the public one.

---

## Choosing a mode (defaults per deployment)

Per the ADR-0010 default table:

`cosign-keyless` is no deployment's default: it must be selected explicitly.

| Deployment shape                         | Default            | Notes                                             |
| ---------------------------------------- | ------------------ | ------------------------------------------------- |
| Self-host, air-gapped (`docker-compose`) | `embedded-ed25519` | The only mode reachable with no network. Default. |
| Self-host, connected, with a cloud KMS   | `cosign-kms`       | Opt in by setting `ATLAS_COSIGN_KMS_REF`.         |
| Self-host, connected, no KMS             | `embedded-ed25519` | No cloud coupling is forced on you.               |
| SaaS / Helm                              | `cosign-kms` at GA | `cosign-keyless` is opt-in.                       |

**Air-gap guidance (read this):** `embedded-ed25519` is the default and
the only mode an air-gapped deployment can use. It is fully hermetic —
no external binary, no network. Do **not** switch an air-gapped
deployment to `cosign-kms`: a KMS is a network service and the export
will fail when it cannot reach the KMS endpoint. If you are unsure
whether your deployment can reach a KMS, stay on `embedded-ed25519`.

---

## Configuration

`atlas oscal sign` and `config-check` select the mode from environment
variables (the server reads only `OSCAL_SIGNING_KEY`):

| Variable                           | Purpose                                                                  |
| ---------------------------------- | ------------------------------------------------------------------------ |
| `ATLAS_OSCAL_SIGNING_MODE`         | Explicit mode: `embedded-ed25519`, `cosign-kms` or `cosign-keyless`.     |
| `ATLAS_COSIGN_KMS_REF`             | The cosign KMS key reference. A set value **infers** `cosign-kms`.       |
| `ATLAS_COSIGN_FULCIO_URL`          | `cosign-keyless`: your Fulcio. Required.                                 |
| `ATLAS_COSIGN_REKOR_URL`           | `cosign-keyless`: your Rekor. Required.                                  |
| `ATLAS_COSIGN_KEYLESS_IDENTITY`    | `verify`: the expected certificate identity (as `--identity`).           |
| `ATLAS_COSIGN_KEYLESS_OIDC_ISSUER` | `verify`: the expected OIDC issuer (as `--issuer`).                      |
| `ATLAS_COSIGN_IDENTITY_TOKEN`      | `cosign-keyless`: the OIDC token `atlas oscal sign` signs with.          |
| `ATLAS_COSIGN_BINARY`              | Override the cosign binary path (default: resolve `cosign` on PATH).     |
| `OSCAL_SIGNING_KEY`                | Hex ed25519 seed or private key for `embedded-ed25519` (else ephemeral). |

**Resolution rules:**

1. If `ATLAS_OSCAL_SIGNING_MODE` is set, it is authoritative. `cosign-kms`
   then **requires** `ATLAS_COSIGN_KMS_REF`.
2. Else if `ATLAS_COSIGN_KMS_REF` is set, the mode is inferred as
   `cosign-kms`.
3. Else the mode is `embedded-ed25519` (the air-gap-safe default).
4. `cosign-keyless` is never inferred. It needs
   `ATLAS_OSCAL_SIGNING_MODE=cosign-keyless` and both URLs.

### `embedded-ed25519` setup

Nothing to install. For a stable identity across exports, set a
persistent key:

```bash
# A 32-byte ed25519 seed, hex-encoded. A 64-byte private key (seed then
# public key, 128 hex characters) is accepted too.
export OSCAL_SIGNING_KEY="$(openssl rand -hex 32)"   # keep this secret
```

Without `OSCAL_SIGNING_KEY`, atlas generates a fresh ephemeral keypair
per process; the public half travels in every manifest, so signatures
stay verifiable but are not anchored to a long-lived identity.

### `cosign-kms` setup

1. **Install cosign** (Apache-2.0; bundle-clean per ADR-0010). Signing needs
   v3.1.7 or later, and atlas refuses to sign with an older release.
   On a host, download it from the
   [v3.1.7 release](https://github.com/sigstore/cosign/releases/tag/v3.1.7) and
   check its SHA-256, as
   [the export guide](../../docs-site/docs/audit/verify-export.md) describes;
   `brew install cosign` installs whatever is latest. In CI, use the
   `sigstore/cosign-installer` action with `cosign-release: "v3.1.7"`.
   cosign v3.0.6 is for verifying old bundles only. Check your key against
   [Keys that cannot sign](#keys-that-cannot-sign).
2. **Create a KMS key** in your cloud and grant the atlas runtime
   identity `sign` + `verify` permission. cosign KMS references:
   - AWS: `awskms:///arn:aws:kms:<region>:<acct>:key/<id>` or `awskms:///alias/<name>`
   - GCP: `gcpkms://projects/<p>/locations/<l>/keyRings/<r>/cryptoKeys/<k>`
   - Azure: `azurekms://<vault>.vault.azure.net/<key>`, or
     `azurekms://<vault>.vault.azure.net/<key>/<version>` to name a version.
     Leave out the `/keys/` of the key's Key Vault URL: cosign would read
     `keys` as the key name, or reject the reference.
   - Vault: `hashivault://<transit-key>`. After a key rotation, set
     `VAULT_KEY_PREFIX=vault:v<n>:` to verify a bundle that version `<n>`
     signed; see
     [the export guide](../../docs-site/docs/audit/verify-export.md).
3. **Configure atlas:**

   ```bash
   export ATLAS_OSCAL_SIGNING_MODE=cosign-kms
   export ATLAS_COSIGN_KMS_REF="awskms:///alias/atlas-oscal"
   # plus the credential variables your provider needs; see the env
   # allowlist note below.
   ```

4. **Verify the config:**

   ```bash
   atlas oscal config-check --probe
   ```

   `--probe` runs a live test sign against the KMS key, proving
   credentials + key-use permission.

> **Credential env allowlist (security note).** The cosign subprocess
> does **not** inherit the atlas process's full environment. Only a
> curated allowlist is forwarded: `PATH`, `HOME`, and the cloud-KMS
> variables named in `envAllowlist` in `internal/oscal/cosign/cosign.go`.
> These are exact names, not prefixes. For Vault they are `VAULT_ADDR`,
> `VAULT_TOKEN` and `VAULT_KEY_PREFIX`, so `VAULT_NAMESPACE`, `BAO_*` and
> `TRANSIT_SECRET_ENGINE_PATH` do not reach cosign. Anything else — your
> database DSN, OAuth signing keys — is withheld. A variable that is not on
> the list has to be added in code (`WithExtraEnvKeys`).

#### Keys that cannot sign

From the cosign v3.1.7 source code, not tried against either service: cosign
hands the key service a SHA-256 digest that these keys do not accept.

| Key that cannot sign   | Use instead                            |
| ---------------------- | -------------------------------------- |
| Azure RSA-3072 or 4096 | Azure EC P-256                         |
| GCP RSA-4096 SHA-512   | GCP EC P-256 or RSA-2048 (PKCS#1 v1.5) |

Keep the old key so that earlier bundles can still be checked. Then run
`atlas oscal config-check --probe`. If you are upgrading, follow the order in
[the upgrade guide](../../docs-site/docs/upgrade.md#export-signing-with-cosign-v31).

### `cosign-keyless` setup

Read [ADR-0016](../adr/0016-oidc-identity-for-keyless-signing.md) first.

1. **Run a private Fulcio and Rekor** whose trust root accepts your atlas
   issuer, and set up `cosign` to trust that Sigstore root.
2. **Get an OIDC token** for atlas's `client:oscal-signer` client.
3. **Configure and sign:**

   ```bash
   export ATLAS_OSCAL_SIGNING_MODE=cosign-keyless
   export ATLAS_COSIGN_FULCIO_URL="https://fulcio.internal.example"
   export ATLAS_COSIGN_REKOR_URL="https://rekor.internal.example"
   export ATLAS_COSIGN_IDENTITY_TOKEN="<token>"
   atlas oscal config-check            # reports whether the token is set
   atlas oscal sign <bundle-dir>
   ```

---

## CLI surface

```bash
# Report the resolved mode and whether prerequisites are met.
atlas oscal config-check            # quick check
atlas oscal config-check --probe    # cosign-kms: live test-sign the KMS key

# Sign an on-disk bundle directory with the configured mode.
atlas oscal sign <bundle-dir>

# Verify a bundle you signed; --key is your KMS reference or hex public key.
atlas oscal verify <bundle-dir> --key <key>
```

`oscal-export` (the full frozen-period export command) is unchanged.

---

## Auditor verification

### `cosign-kms` bundles — stock cosign

An auditor verifies these with **stock
cosign**, no atlas-specific tooling. Point them at
`docs-site/docs/audit/verify-export.md`, which carries the script
(`verify-export.sh`), or use `atlas oscal verify --key <kms-ref>`. Give them your public key
(`cosign public-key --key <kms-ref>`) separately from the bundle.

`atlas oscal verify` needs `--key` for these bundles, with the exact KMS
reference and not a public key file, so publish the reference too.

The operator can also publish the KMS public key (`cosign public-key
--key <kms-ref> > atlas-oscal.pub`) so verifiers use a plain key file.

### `cosign-keyless` bundles

```bash
atlas oscal verify <bundle-dir> \
  --identity <identity> --issuer <issuer> --rekor-url <your Rekor>
```

The identity and issuer in a bundle were written by whoever made it, so publish
both, and your Rekor address, to your auditor separately. See
`docs-site/docs/audit/verify-export.md`.

### `embedded-ed25519` bundles

```bash
atlas oscal verify <bundle-dir> --key <public key>
```

The manifest carries the ed25519 public key and the signature over the
digest; verification is fully in-process. Publish the public key separately;
the auditor passes it as `--key`.

---

## Testing the KMS path locally (LocalStack round-trip)

The slice-413 integration test exercises the cosign exec boundary with a
**local-key stand-in** — it proves the argv and offline flags are correct,
but never drives the real `awskms://` provider path against a KMS. Slice
425 adds an **opt-in** integration test
(`internal/oscal/cosign/cosign_kms_localstack_integration_test.go`) that
drives the REAL `Client.SignBlob` / `Client.VerifyBlob` (`awskms:///alias/...`)
against a hermetic **LocalStack KMS** sandbox — no real cloud KMS, no real
key material.

It is **off by default** (so the standard `Go · integration` job stays
green without LocalStack) and runs only when its env gate is set AND
`cosign` + the `aws` CLI are on PATH AND LocalStack is reachable; otherwise
it `t.Skip`s with a note.

To run it locally:

```bash
# 1. Start a community-edition LocalStack with KMS only (no license needed).
docker run -d --name localstack -p 4566:4566 \
  -e SERVICES=kms localstack/localstack:3.8
# wait until http://localhost:4566/_localstack/health reports kms available

# 2. cosign + the aws CLI must be installed (brew install cosign awscli).

# 3. Opt in via the env gate and run the cosign integration tests.
export ATLAS_COSIGN_KMS_LOCALSTACK=1
export ATLAS_COSIGN_KMS_LOCALSTACK_ENDPOINT=http://localhost:4566   # default
go test -count=1 -tags=integration -run TestIntegration_LocalStackKMS -v \
  ./internal/oscal/cosign/...
```

The test creates an ephemeral `ECC_NIST_P256` / `SIGN_VERIFY` key in
LocalStack, signs a blob through the real provider path, asserts
`verify-blob` succeeds for the unmodified blob and **fails** for a mutated
one, and asserts no credential material leaks into cosign's output. It uses
LocalStack dummy credentials (`AWS_ACCESS_KEY_ID=test`); no real key
material is involved. In CI, LocalStack is wired into the integration
harness as an **optional** dependency on the shard that owns
`internal/oscal/cosign` (`.github/workflows/ci.yml`, leg B3); other legs —
and any environment without the gate — skip it.

> Why the test forwards `AWS_ENDPOINT_URL*` via `WithExtraEnvKeys`: the
> sandbox endpoint redirects the cosign awskms provider to LocalStack
> instead of real AWS. This uses the documented env-allowlist extension
> seam — it is **not** a change to the signing code.

---

## Migration / backward compatibility

A bundle signed by the **pre-slice-413** ed25519 path has **no `mode`
field** in its manifest. Verification still works: an absent/empty mode
**defaults to `embedded-ed25519`**, so every prior export verifies
exactly as before. No re-signing is required. (Tested:
`internal/oscal/sign_cosign_test.go`
`TestBackwardCompat_OldManifestVerifies`.)

---

## Failure modes & troubleshooting

| Symptom                                                | Cause / fix                                                                 |
| ------------------------------------------------------ | --------------------------------------------------------------------------- |
| `cosign binary not found`                              | Install cosign, set `ATLAS_COSIGN_BINARY`, or switch to `embedded-ed25519`. |
| `cosign-kms requires ATLAS_COSIGN_KMS_REF to be set`   | Set the KMS reference, or use `embedded-ed25519`.                           |
| `config-check --probe` → `KMS key … not usable`        | Cloud credentials / IAM: the runtime identity lacks `kms:Sign` on the key.  |
| `KMS reference … does not use a known provider scheme` | Use an `awskms://` / `gcpkms://` / `azurekms://` / `hashivault://` URI.     |
| `bundle digest mismatch — members changed`             | A member file was altered after signing. The bundle is not authentic.       |
| `cosign-keyless requires ATLAS_COSIGN_FULCIO_URL …`    | Set both `ATLAS_COSIGN_FULCIO_URL` and `ATLAS_COSIGN_REKOR_URL`.            |
| `cosign-keyless requires an OIDC identity token …`     | Set `ATLAS_COSIGN_IDENTITY_TOKEN`.                                          |
