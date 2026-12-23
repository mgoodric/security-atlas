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
  for either signing mode and recomputes everything for you.

Verification is entirely **offline and read-only**. Nothing you run here
contacts the operator's system or modifies the bundle.

!!! note "Scope of this page"

    This page covers the two signing modes that ship today:
    `embedded-ed25519` and `cosign-kms`. A keyless / transparency-log
    (Fulcio + Rekor) mode is **not** available, so do not expect a Rekor
    inclusion proof or a `--certificate-identity` flow — neither applies
    to a bundle produced by the current release.

## 1. Determine which mode the bundle used

Open `manifest.json` and read `signature.mode`:

```bash
cat manifest.json | jq .signature.mode
```

| `signature.mode`     | Verify with                                                  |
| -------------------- | ------------------------------------------------------------ |
| `"cosign-kms"`       | Stock `cosign verify-blob` (§2) or `atlas oscal verify` (§3) |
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

- The `cosign` binary (`brew install cosign`, or download a release from
  the sigstore project).
- The operator's **public key file** — ask the operator to publish it
  with `cosign public-key`, giving you a file such as `atlas-oscal.pub`.
  This is the key you trust; see [Trusting the key](#trusting-the-key)
  below. Do **not** trust a key that arrives only inside the bundle.

### Step 1 — check the members, then recompute the bundle digest

The digest is built from the names and hashes `manifest.json` states, so
check both first. Run this in the bundle directory and stop unless it
prints four lines ending `.json: OK` followed by `members: OK`:

```bash
# Exactly the four documents, once each, each with a plain 64-hex hash,
# and each file matching it. Any failure ends in STOP and a non-zero status.
jq -e '([.members[].filename] | sort) ==
         ["assessment-plan.json","assessment-results.json","poam.json","ssp.json"]
       and all(.members[].sha256; length == 64 and (test("[^0-9a-f]") | not))' \
    manifest.json > /dev/null \
  && jq -r '.members[] | "\(.sha256)  \(.filename)"' manifest.json \
     | tr -d '\r' | sha256sum --strict -c - \
  && echo "members: OK" \
  || { echo "members: STOP, do not trust this bundle"; false; }
```

The signature is over a **deterministic digest** of the bundle: the
sha256 over the sorted `filename:memberhash` lines of every member listed
in `manifest.json`, plus one `freeze_revision:<n>:<revision_hash>` line
when the manifest carries `freeze_revision`. Every bundle exported since
freeze revisions were added (#1742) carries it: `1` for the original
freeze, higher when a historical import amended the frozen period. That
line binds the bundle to the exact frozen population it was drawn from.
Recompute the digest with stock tools and confirm it matches the digest
the manifest records:

```bash
# Rebuild the signed digest from the manifest's member list, plus the
# freeze-revision line when the manifest has one.
jq -r '(.members[] | "\(.filename):\(.sha256)"),
       (select(.freeze_revision) | "freeze_revision:\(.freeze_revision):\(.revision_hash)")' \
    manifest.json \
  | LC_ALL=C sort \
  | tr -d '\r' > lines.txt
# Append the trailing newline each line is hashed with, then sha256 it.
recomputed=$(sha256sum lines.txt | cut -d' ' -f1)

echo "recomputed: $recomputed"
echo "manifest:   $(jq -r .signature.digest manifest.json)"
[ "$recomputed" = "$(jq -r .signature.digest manifest.json | tr -d '\r')" ] \
  && echo "digest: OK" \
  || { echo "digest: STOP, do not trust this bundle"; false; }
```

Stop unless it prints `digest: OK`: the two values **must** match. The signature binds each member's filename
and hash, and the revision number and its hash. These envelope fields are
**not signed**, so they can be edited without verification failing:
`schema_version`, `audit_period_id`, `frozen_at`, `oscal_version`,
`generated_at`, `requested_by`, `amended_by_import`, `amend_reason`, and
each member's `model_type` and `size_bytes`. Treat them as labels and
confirm any you rely on with the operator.

The recorded `sha256` of each member is not signed itself. `atlas oscal
verify` recomputes every hash from the content and ignores the recorded
value, so an edit to that value alone still verifies; the check above is
what ties this recipe to the files.

### Step 2 — verify the signature over that digest

Extract the signature from the manifest, write the **raw digest bytes** to
a file, and run `cosign verify-blob`:

```bash
# The signature, written to a file (cosign --signature takes a path).
jq -r .signature.signature manifest.json > bundle.sig
# The blob cosign verifies is the RAW bytes of the digest you recomputed in
# Step 1 (from lines.txt), not the one the manifest states.
sha256sum lines.txt | cut -d' ' -f1 | xxd -r -p > bundle.digest

cosign verify-blob \
  --key atlas-oscal.pub \
  --signature bundle.sig \
  --insecure-ignore-tlog=true \
  bundle.digest
```

A successful run prints `Verified OK`. A tampered bundle fails: either the
recomputed digest in Step 1 no longer matches the manifest, or
`cosign verify-blob` rejects the signature with a non-zero exit.

!!! info "Why `--insecure-ignore-tlog=true`?"

    These bundles are signed against a cloud KMS key only — they are
    **never** uploaded to a Sigstore transparency log (Rekor). The flag
    name is cosign's; here it means "do not require a Rekor entry,"
    which is correct for this signing mode. It does **not** weaken the
    signature check itself — the signature over the bundle digest is
    still fully validated against the operator's public key.

!!! tip "Using the KMS reference directly"

    The manifest's `signature.key_ref` records the operator's KMS key
    reference (e.g. `awskms:///alias/<operator-key>`). If you have your
    own read access to that KMS key, you may pass `--key "<key_ref>"`
    instead of the exported `.pub` file. Most external auditors will not
    have KMS access, so the published public-key file is the usual path.

## 3. Verify with `atlas oscal verify` (either mode)

If the operator gives you the `atlas` CLI, a single command verifies a
bundle of **either** mode — it reads `signature.mode`, recomputes the
digest, and validates the signature for you:

```bash
atlas oscal verify <bundle-dir>
```

It also takes the single `.json` file that the web app's **Export OSCAL bundle**
button saves, which holds the manifest fields and every member:

```bash
atlas oscal verify oscal-bundle-<period-id>-<date>.json
```

Do not reformat that file first: the signature covers each member's exact
bytes.

A successful run prints, for example:

```
OK: <bundle-dir> verifies (mode=embedded-ed25519)
  public_key: <64 hex characters>
  Compare it with the key the operator published.
```

For `embedded-ed25519`, `OK` means the bundle matches the key it carries.
It does not say whose key that is; see [Trusting the key](#trusting-the-key).

For an `embedded-ed25519` bundle this is fully in-process: the manifest
carries the ed25519 public key and the signature over the digest, and
verification needs no external tool. For a `cosign-kms` bundle, `atlas
oscal verify` shells out to `cosign` and resolves the key from the
manifest's `key_ref`, so it requires `cosign` on `PATH` and read access to
that KMS key — if you lack KMS access, use the stock public-key path in §2
instead.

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
| Envelope labels (period id, dates, requester)  | No — see the unsigned fields in §2, Step 1      |
| Signed by the holder of the operator's key     | Yes — the signature validates against that key  |
| The key is genuinely the operator's            | Only if you obtained it out-of-band (see below) |
| An independent timestamp / non-repudiation log | No — these modes do not use a transparency log  |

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
compare it with the `public_key` that `atlas oscal verify` prints (or
`jq -r .signature.public_key <file>`). If they differ, or the operator has
no lasting key to give you, the bundle is not shown to be theirs. An
operator gets a lasting key by
[setting the export signing key](../install.md#set-the-export-signing-key).

## Where to read more

- **Operator configuration** (how the operator sets up signing modes,
  KMS keys, and publishes the public key) lives in the operator runbook:
  [`docs/runbooks/oscal-signing.md`](https://github.com/mgoodric/security-atlas/blob/main/docs/runbooks/oscal-signing.md).
  That document is the operator's source of truth; this page is the
  auditor-facing derivative and does not repeat its configuration content.
- **How the bundle is produced** — see the
  [OSCAL SSP export walkthrough](../walkthroughs/oscal-ssp-export.md).
- **The signing design decision** — [ADR-0010](https://github.com/mgoodric/security-atlas/blob/main/docs/adr/0010-oscal-cosign-signing.md).
