# Verify a signed OSCAL export

You have been handed a security-atlas OSCAL export bundle — a directory
containing `ssp.json`, `assessment-plan.json`, `assessment-results.json`,
`poam.json`, and a `manifest.json`. This page tells you how to confirm,
independently, that the bundle is **authentic** (signed by the operator's
key) and **untampered** (no member has been altered since it was signed).

You can do this two ways:

- **Stock `cosign`** — for bundles signed in `cosign-kms` mode. No
  security-atlas software required; you use the `cosign` binary you would
  use to verify any other signed artifact.
- **`atlas oscal verify`** — a single-command convenience path that works
  for every signing mode and recomputes everything for you.

Verification is **read-only**: nothing you run here modifies the bundle. An
`embedded-ed25519` bundle verifies offline. A `cosign-kms` bundle verifies
offline against a public key file; a KMS reference needs access to that KMS.
A `cosign-keyless` bundle contacts the operator's transparency log.

!!! note "Scope of this page"

    This page covers three signing modes: `embedded-ed25519`,
    `cosign-kms` and `cosign-keyless`. Keyless signing is opt-in, and only
    against a Sigstore (Fulcio + Rekor) that the operator runs, never the
    public one.

## 1. Determine which mode the bundle used

Open `manifest.json` and read `signature.mode`:

```bash
cat manifest.json | jq .signature.mode
```

| `signature.mode`     | Verify with                                                  |
| -------------------- | ------------------------------------------------------------ |
| `"cosign-kms"`       | Stock `cosign verify-blob` (§2) or `atlas oscal verify` (§3) |
| `"cosign-keyless"`   | `atlas oscal verify` (§3)                                    |
| `"embedded-ed25519"` | `atlas oscal verify` (§3)                                    |
| absent / `""`        | Treat as `embedded-ed25519` (a pre-2026 export)              |

The mode tells you which verification path to follow. If the field is
absent, the bundle predates the mode discriminator and is an
`embedded-ed25519` bundle — use §3.

## 2. Verify a `cosign-kms` bundle with stock cosign

This is the path that needs **no security-atlas tooling**. You verify the
bundle's signature with the stock [`cosign`](https://docs.sigstore.dev/)
binary against a public key the operator publishes.

### What you need

- The `cosign` binary, v3.1.7 or later. security-atlas is tested with v3.1.7,
  so use that version; an older release is needed only for the old Azure RSA
  bundles described below. `brew install cosign` installs the latest one, so
  [download it from the release](#download-cosign).
- The operator's **public key file** — ask the operator to publish it
  with `cosign public-key`, giving you a file such as `atlas-oscal.pub`.
  This is the key you trust; see [Trusting the key](#trusting-the-key)
  below. Do **not** trust a key that arrives only inside the bundle.

### Download cosign

The files are on the
[v3.1.7 release](https://github.com/sigstore/cosign/releases/tag/v3.1.7):
`cosign-darwin-arm64` for macOS on Apple silicon, `cosign-linux-amd64` for
Linux on x86-64. For another machine, take its file from that page. On Linux,
make the first line `file=cosign-linux-amd64`:

```bash
file=cosign-darwin-arm64
base=https://github.com/sigstore/cosign/releases/download/v3.1.7
curl -LO "$base/$file"
curl -LO "$base/cosign_checksums.txt"
grep " $file\$" cosign_checksums.txt | shasum -a 256 -c -
```

Go on only if the last command prints the file name followed by `OK`. A
minimal Linux may lack `shasum`; there, end that line with `sha256sum -c -`
instead. The checksum file comes from the same release as `cosign`, so this
catches a damaged download, not a replaced release. If you already have a
`cosign` you trust, the release also has `cosign_checksums.txt.sigstore.json`,
a signature of the checksum file.

Then put the file in a directory you own, as `cosign`, ahead of the rest of
your `PATH`:

```bash
mkdir -p "$HOME/.local/bin"
install -m 0755 "$file" "$HOME/.local/bin/cosign"
export PATH="$HOME/.local/bin:$PATH"
cosign version
```

`cosign version` must show v3.1.7. If it does not, another `cosign` comes first,
such as one from Homebrew. The `export` lasts for this shell only, so run the
check in it.

### Get the script

Save [`verify-export.sh`](verify-export.sh) from this page. Do not use a
copy that arrived with the bundle. It needs `bash`, `jq`, `sha256sum` and
`cosign`, and none of security-atlas. For a signature made with a hash that
`cosign` does not try for your key it also needs `openssl` (the one macOS ships
will do). The script says so when it gets there, and ends with status 2 if
`openssl` is missing.

If `sha256sum` is missing, install GNU coreutils: your Linux distribution's
`coreutils` package, or on macOS:

```bash
brew install coreutils
export PATH="$(brew --prefix)/opt/coreutils/libexec/gnubin:$PATH"
```

The `export` matters: Homebrew can install the command as `gsha256sum`, and
that directory holds it under the name `sha256sum`.

The whole script:

```bash
--8<-- "audit/verify-export.sh"
```

### Run it

First copy the bundle directory to local storage that only you can write to,
and check that copy. Read the four documents from the same copy afterwards: a
shared or synced folder can change between the check and your reading. Keep
`verify-export.sh` and the public key file **outside** the bundle directory, so
that neither can be a file that came with the bundle.

Run it with `bash`, naming the bundle directory and the operator's public
key (a `.pub` file or a KMS reference):

```bash
bash verify-export.sh ./bundle-directory atlas-oscal.pub
```

The bundle is verified only if the last line starts with `OK:` and the exit
status is 0.

| Exit status | Last line                          | Meaning                                                  |
| ----------- | ---------------------------------- | -------------------------------------------------------- |
| `0`         | `OK: ...`                          | The four documents are signed by your key                |
| `1`         | `STOP, do not trust this bundle`   | The bundle failed a check                                |
| `2`         | `could not check this bundle; ...` | No answer: fix the reason printed above it and run again |

Status `2` covers a missing tool, wrong arguments, a mistyped key path, an
unreachable KMS, a `cosign` release that does not accept these options, and a
bundle that is not `cosign-kms`. It says nothing about the bundle either way,
and an altered bundle can end there too, so do not rely on the bundle until a
run ends in `OK:`. Any other status also means it is not verified.

These codes are the script's only. [`atlas oscal verify`](#3-verify-with-atlas-oscal-verify-any-mode)
does not use them: it exits non-zero with `verification FAILED` for a bad bundle,
and also when `cosign` is missing or the KMS cannot be reached.

The script hashes the four documents itself, builds the signed digest from
those hashes plus the freeze revision in `manifest.json`, and asks `cosign`
to check the signature over that digest. It writes nothing into the bundle. It
refuses a manifest that does not list exactly those four documents.

A signature does not record which hash it was made with, and `cosign` tries
only one for each key: SHA-256, SHA-384 or SHA-512 by the size of an EC key, and
SHA-256 for an RSA key. cosign v3.1.7 also signs that way. Older cosign releases
let the key service choose the hash (Vault: SHA-256; AWS, Azure and GCP: the
key's own). If `cosign` refuses a signature, the script checks it once more
against the public key (your `.pub` file, or the one `cosign` reads from the KMS
reference), and then, for an EC P-256, P-384 or P-521 key or an RSA key of 2048
bits or more, with `openssl` and the other two hashes. The `OK:` line ends by
saying which program checked the signature. `atlas oscal verify` does the same,
without `openssl`.

The `OK:` line names the freeze revision and revision hash that the signature
covers. Rely on those values: if `manifest.json` repeats a key, another program
may show you a different one. For an export from before freeze revisions, the
line says there is none.

### What is signed

The signature is over the sha256 of the sorted `filename:sha256` lines of
the four documents, plus one `freeze_revision:<n>:<revision_hash>` line.
Every bundle exported since freeze revisions were added (#1742) has that
line: `1` for the original freeze, higher when a historical import amended
the frozen period. It binds the bundle to the frozen population it was
drawn from.

These envelope fields are **not signed**, so they can be edited without
verification failing: `schema_version`, `audit_period_id`, `frozen_at`,
`oscal_version`, `generated_at`, `requested_by`, `amended_by_import`,
`amend_reason`, each member's `model_type`, `size_bytes` and `sha256`, and a
keyless signature's `rekor_log_index`.
Treat them as labels and confirm any you rely on with the operator.
(`atlas oscal verify` recomputes each `sha256` and ignores the recorded one;
the script also refuses one that does not match its file.) Files in the
bundle directory other than the four documents and `manifest.json` are not
covered at all.

!!! info "Why no transparency-log entry?"

    These bundles are signed against a cloud KMS key only — they are
    **never** uploaded to a Sigstore transparency log (Rekor). The script
    therefore tells `cosign` to require no Rekor entry
    (`--rekor-threshold=0`), which is correct for this signing mode. It does
    **not** weaken the signature check itself — the signature over the bundle
    digest is still fully validated against the operator's public key.

!!! tip "Using the KMS reference directly"

    If the operator **gave you** their KMS key reference (e.g.
    `awskms:///alias/<operator-key>`) and you can use that key, pass it as
    the script's second argument instead of a `.pub` file. An `azurekms://`
    reference needs the Key Vault key permissions `get` and `verify`; with read
    access alone the script ends with status 2. Never copy it
    from `manifest.json`: whoever altered a bundle could have re-signed it
    with their own key and recorded that reference. Most external auditors
    will not have KMS access, so the published public-key file is the usual
    path.

!!! warning "Some keys: a good bundle can get STOP"

    In the cases below a good signature is refused. A refused bundle is still
    not verified: rely on it only after a run ends in `OK:`.

    **HashiCorp Vault RSA keys.** Vault itself refuses these signatures for a
    `hashivault://` reference. The script and `atlas oscal verify` then check
    against the public key that `cosign` reads from the reference. This was not
    tried against a live Vault, so prefer the `.pub` file.

    **HashiCorp Vault, after a key rotation**
    ([cosign#1351](https://github.com/sigstore/cosign/issues/1351)). cosign
    checks against key version 1 unless told otherwise, so a bundle signed by
    a later version gets STOP. Ask the operator which version signed the
    bundle; the bundle does not record it. A bundle signed by the latest version
    may also pass without it, through the public-key check above (not tried
    against a live Vault). Otherwise do one of these:

    - Use the `.pub` file the operator published **for that version**.
    - Name the version when you run the check, keeping the last colon. For
      version 2, with the script or with
      [`atlas oscal verify`](#3-verify-with-atlas-oscal-verify-any-mode):

        ```bash
        VAULT_KEY_PREFIX=vault:v2: bash verify-export.sh ./bundle-directory hashivault://<transit-key>
        VAULT_KEY_PREFIX=vault:v2: atlas oscal verify ./bundle-directory --key hashivault://<transit-key>
        ```

    An older `atlas` does not pass `VAULT_KEY_PREFIX` to `cosign`. If it still
    fails with the right version named, use the script.

    **Azure Key Vault, after a key rotation.** An `azurekms://` reference with
    no version checks against the latest key version, so an older bundle gets
    STOP on every run. Ask the operator which version signed the bundle and
    name it: `azurekms://<vault-host>/<key>/<version>`. A `.pub` file must also
    be for the version that signed. Use the script:
    [`atlas oscal verify`](#3-verify-with-atlas-oscal-verify-any-mode) uses the
    reference in the manifest, and `--key` must equal that recorded reference
    exactly, so you cannot name a version there.

<!-- older-cosign:start -->

!!! warning "Azure RSA bundles signed with cosign v3.1.3 or older"

    Up to v3.1.3, cosign added an extra wrapper (ASN.1) around a signature
    from an Azure RSA key. cosign v3.1.7 does not remove it, so a good bundle
    signed that way does not verify: with a `.pub` file the script ends in
    STOP. There are two ways to verify such a period:

    - Ask the operator to export it again, with cosign v3.1.7 on their host
      and an EC P-256 or RSA-2048 key. The new signature verifies against the
      `.pub` file of the key that made it.
    - Keep the old bundle and run the script with cosign v3.0.6
      ([release](https://github.com/sigstore/cosign/releases/tag/v3.0.6)) and
      the `azurekms://` reference, not a `.pub` file. This needs the Key Vault
      key permissions `get` and `verify`. v3.0.6 refuses a few good signatures for good
      ([cosign#3709](https://github.com/sigstore/cosign/issues/3709)); for those
      only a new export helps.

    This comes from the source code of cosign; it was not tried against a live
    Key Vault.

<!-- older-cosign:end -->

## 3. Verify with `atlas oscal verify` (any mode)

If the operator gives you the `atlas` CLI, a single command verifies a
bundle of **any** mode — it reads `signature.mode`, recomputes the
digest, and validates the signature for you:

```bash
atlas oscal verify <bundle-dir> --key <the operator's key>
```

(For a `cosign-keyless` bundle, pass `--identity`, `--issuer` and `--rekor-url`
instead.)

It also takes the single `.json` file that the web app's **Export OSCAL bundle**
button saves, which holds the manifest fields and every member:

```bash
atlas oscal verify oscal-bundle-<period-id>-<date>.json --key <the operator's key>
```

Do not reformat that file first: the signature covers each member's exact
bytes.

Pass what the operator gave you. Verification fails unless the bundle matches
it, and **without `--key`, or both `--identity` and `--issuer`, the command exits
non-zero** and reports the signer as not checked.

| Flag                     | What it does                                                                              |
| ------------------------ | ----------------------------------------------------------------------------------------- |
| `--key`                  | the KMS key reference (`cosign-kms`) or the hex public key (`embedded-ed25519`)           |
| `--identity`, `--issuer` | the certificate identity and OIDC issuer (`cosign-keyless`); give both                    |
| `--rekor-url`            | the operator's Rekor address (`cosign-keyless`), compared exactly, trailing slash and all |
| `--allow-bundle-address` | lets `cosign` contact the Rekor address that only the bundle names                        |
| `--skip-signer-check`    | exit 0 with no expected signer, for checking your own export                              |

`ATLAS_COSIGN_KEYLESS_IDENTITY`, `ATLAS_COSIGN_KEYLESS_OIDC_ISSUER` and
`ATLAS_COSIGN_REKOR_URL` stand in for `--identity`, `--issuer` and
`--rekor-url`. One that is set and empty is refused. An expected key, identity
or issuer also fails a bundle signed in a mode that has no such thing.

| Exit status | Meaning                                                                                                                                         |
| ----------- | ----------------------------------------------------------------------------------------------------------------------------------------------- |
| `0`         | verified as the expected signer, or the signer check was skipped                                                                                |
| `1`         | refused or failed, or could not be checked (wrong arguments, missing `cosign`, unreachable KMS): read the message before distrusting the bundle |
| `3`         | it matches its signature, but nothing said who should have signed it                                                                            |

A successful run prints, for example:

```
OK: <bundle-dir> verifies (mode=embedded-ed25519)
  public_key: <64 hex characters> (matches the expected value)
```

With `--skip-signer-check` the first line ends `SIGNER NOT CHECKED`: the bundle
matches the key it carries, which says nothing about whose key that is; see
[Trusting the key](#trusting-the-key).

For an `embedded-ed25519` bundle this is fully in-process: the manifest
carries the ed25519 public key and the signature over the digest, and
verification needs no external tool. For a `cosign-kms` bundle, `atlas
oscal verify` shells out to `cosign`, so it requires `cosign` on `PATH` and
permission to use that KMS key (for Azure Key Vault, `get` and `verify`). It
needs `--key` with the operator's KMS reference, exactly as they give it, and
refuses the bundle otherwise: the reference in the bundle was chosen by its
maker, and nothing is asked of a KMS on its word. If you lack KMS access, use
the stock public-key path in §2 instead.

A `cosign-keyless` bundle also needs `cosign` on `PATH`. `atlas oscal verify`
checks the signature against the certificate in the bundle and asks `cosign` to
check that certificate and the operator's Rekor log. Give the log's address with
`--rekor-url`: the one recorded in the bundle is refused unless it is the same.
`cosign` must already trust the operator's private Sigstore root; ask the
operator how to set that up. `atlas` passes `cosign` only a short list of
environment variables, so `SIGSTORE_*` variables do not reach it. A successful
run with `--identity`, `--issuer` and `--rekor-url` prints:

```
OK: <bundle-dir> verifies (mode=cosign-keyless)
  certificate_identity: <who the certificate was issued to> (matches the expected value)
  certificate_oidc_issuer: <who vouched for that identity> (matches the expected value)
```

A download saved by an older release, one with no `freeze_revision`, does
not verify: it left out signed values. It has not necessarily been altered,
but nothing shows that it was not. Do not rely on it; ask the operator to
export the period again.

`atlas oscal verify` also refuses a file with a duplicate, unknown or
differently-capitalised key, and a bundle that does not hold exactly
`ssp.json`, `assessment-plan.json`, `assessment-results.json` and
`poam.json`.

## What verification proves (and what it does not)

| Property                                       | Covered?                                        |
| ---------------------------------------------- | ----------------------------------------------- |
| No member file altered since signing           | Yes — the digest is over every member's hash    |
| Envelope labels (period id, dates, requester)  | No — see [What is signed](#what-is-signed)      |
| Signed by the holder of the operator's key     | Yes, when you pass it (`--key`, or §2)          |
| Keyless: signed as the operator's identity     | Only if identity and issuer match theirs        |
| The key is genuinely the operator's            | Only if you obtained it out-of-band (see below) |
| An independent timestamp / non-repudiation log | No — keyless logs to the operator's own Rekor   |

## Trusting the key

A signature only means as much as your trust in the key that made it. For
the `cosign-kms` mode, obtain the operator's public key (or confirm the
`key_ref`) through a channel **independent of the bundle** — the
operator's published documentation, a key fingerprint confirmed
out-of-band, or your own access to the KMS key. A public key that arrives
only inside the same bundle proves nothing about who produced it: a
tamperer who could rewrite a member could also swap in their own key. The
operator establishes that out-of-band link; this page is the verifier's
half of it.

The same applies to `embedded-ed25519`, the mode the self-host bundle uses.
Ask the operator for their public key, the 64 hex characters in
`signature.public_key`, through a channel independent of the bundle, and
pass it to `atlas oscal verify --key` (or compare it with
`jq -r .signature.public_key <file>`). If they differ, or the operator has
no lasting key to give you, the bundle is not shown to be theirs. An
operator gets a lasting key by
[setting the export signing key](../install.md#set-the-export-signing-key).

For `cosign-keyless` there is no long-lived key. The identity and issuer that
`atlas oscal verify` prints are taken from the bundle, so they do not by
themselves say the operator signed it. Get both values from the operator through a channel
independent of the bundle and pass them as `--identity` and `--issuer`. If
verification then fails, the bundle is not shown to be theirs.

## Where to read more

- **Operator configuration** (how the operator sets up signing modes,
  KMS keys, and publishes the public key) lives in the operator runbook:
  [`docs/runbooks/oscal-signing.md`](https://github.com/mgoodric/security-atlas/blob/main/docs/runbooks/oscal-signing.md).
  That document is the operator's source of truth; this page is the
  auditor-facing derivative and does not repeat its configuration content.
- **How the bundle is produced** — see the
  [OSCAL SSP export walkthrough](../walkthroughs/oscal-ssp-export.md).
- **The signing design decision** — [ADR-0010](https://github.com/mgoodric/security-atlas/blob/main/docs/adr/0010-oscal-cosign-signing.md).
