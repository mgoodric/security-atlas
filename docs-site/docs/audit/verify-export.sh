#!/usr/bin/env bash
# Verify a cosign-kms security-atlas OSCAL export bundle with stock tools:
# jq, sha256sum and cosign.
#
#   bash verify-export.sh <bundle-directory> <public-key>
#
# <public-key> is the key you got from the operator: a .pub file or a KMS
# reference, never anything taken from the bundle.
#
# Nothing in the bundle is written. The exit status says what happened:
#
#   0  the bundle is verified: the last line starts with OK
#   1  do not trust this bundle: it failed a check
#   2  could not check: nothing is known about the bundle, so do not rely on it
set -euo pipefail
export LC_ALL=C

# "unchecked" until a check fails (bad) or every check passes (ok), so that an
# error nobody foresaw never reads as a bad bundle or a good one.
result=unchecked
work=
finish() {
  # A failed clean-up must not turn into a status of its own.
  [ -z "$work" ] || rm -rf "$work" || true
  case $result in
    ok) exit 0 ;;
    bad)
      echo "STOP, do not trust this bundle" >&2 || true
      exit 1
      ;;
    *)
      echo "could not check this bundle; do not rely on it until a run ends in OK" >&2 || true
      exit 2
      ;;
  esac
}
trap finish EXIT

# The bundle failed a check.
fail() {
  result=bad
  echo "$*" >&2 || true
  exit 1
}

# The check itself could not be made.
cannot() {
  echo "$*" >&2 || true
  exit 2
}

# A check of the manifest: true or false. jq answers 1 for false, and 4 or 5
# (by version) for a file that is not JSON; a crash or any other status says
# nothing about the bundle.
holds() {
  local status=0
  jq -e "$@" >/dev/null || status=$?
  case $status in
    0) return 0 ;;
    1 | 4 | 5) return 1 ;;
    *) cannot "jq failed with status $status" ;;
  esac
}

for tool in jq sha256sum cosign; do
  command -v "$tool" >/dev/null || cannot "$tool is not installed"
done
# Without regular expressions jq fails as it does for a bad file, so ask first.
jq -e -n '"a" | test("a")' >/dev/null || cannot "jq does not work, or lacks regular expressions"

[ $# -eq 2 ] || cannot "usage: bash verify-export.sh <bundle-directory> <public-key>"
bundle=$1
key=$2
[ -n "$key" ] || cannot "no public key given"
[ -d "$bundle" ] || cannot "the bundle directory does not exist or is not a directory"

manifest=$bundle/manifest.json
[ -f "$manifest" ] || cannot "no manifest.json in the bundle directory"
[ -r "$manifest" ] || cannot "cannot read manifest.json"
holds -s 'length == 1 and (.[0] | type == "object")' "$manifest" ||
  fail "manifest.json is not one JSON object"
# With each of the four names matched once below, this leaves no room for more.
holds '.members | type == "array" and length == 4' "$manifest" ||
  fail "manifest.json does not list exactly four documents"

work=$(mktemp -d)
hex64='^[0-9a-f]{64}$'

# The signature covers one "name:sha256" line per document, plus the freeze
# revision line, in this order. The hashes come from the files themselves.
: >"$work/lines"
frozen="no freeze revision (an export from before freeze revisions)"
for name in assessment-plan.json assessment-results.json freeze_revision poam.json ssp.json; do
  if [ "$name" = freeze_revision ]; then
    # Bundles from before freeze revisions have neither field.
    has=$(jq -r 'has("freeze_revision"), has("revision_hash")' "$manifest" | tr -d '\r\n')
    [ "$has" != falsefalse ] || continue
    [ "$has" = truetrue ] || fail "freeze_revision and revision_hash must come together"
    revision=$(jq -r '.freeze_revision | if type == "number" then tostring else "" end' "$manifest" | tr -d '\r')
    [[ $revision =~ ^[1-9][0-9]*$ ]] || fail "freeze_revision is not a positive whole number"
    holds '.revision_hash | type == "string" and length == 64 and (test("[^0-9a-f]") | not)' \
      "$manifest" || fail "revision_hash is not 64 hex characters"
    revision_hash=$(jq -r .revision_hash "$manifest" | tr -d '\r')
    echo "freeze_revision:$revision:$revision_hash" >>"$work/lines"
    frozen="freeze_revision $revision (revision_hash $revision_hash)"
    continue
  fi
  file=$bundle/$name
  [ -f "$file" ] && [ ! -L "$file" ] || fail "$name is missing or is not a regular file"
  hash=$(sha256sum <"$file" | cut -d' ' -f1)
  [[ $hash =~ $hex64 ]] || cannot "could not hash $name"
  holds --arg name "$name" --arg hash "$hash" \
    '[.members[]? | select(.filename == $name) | .sha256] == [$hash]' \
    "$manifest" || fail "$name does not match the hash in manifest.json"
  echo "$name:$hash" >>"$work/lines"
done

digest=$(sha256sum <"$work/lines" | cut -d' ' -f1)
[[ $digest =~ $hex64 ]] || cannot "could not compute the digest"

holds '.signature.mode == "cosign-kms"' "$manifest" ||
  cannot "not a cosign-kms bundle; this script cannot verify it (see atlas oscal verify)"
holds --arg digest "$digest" '.signature.digest == $digest' "$manifest" ||
  fail "the documents or the freeze revision differ from what was signed"
holds '.signature.signature | type == "string" and length > 0 and (test("[^A-Za-z0-9+/=]") | not)' \
  "$manifest" || fail "the signature is missing or is not base64"
jq -r .signature.signature "$manifest" | tr -d '\r\n' >"$work/signature"

# cosign gets the raw bytes of the digest computed above.
for ((i = 0; i < 64; i += 2)); do
  printf "\\x${digest:i:2}"
done >"$work/digest"
[ "$(wc -c <"$work/digest")" -eq 32 ] || cannot "could not write the digest"

# A signature does not record its hash, and cosign takes one per run. Older
# cosign releases let the key service choose it (Vault: SHA-256; AWS, Azure
# and GCP: the key's own); cosign v3.1.7 chooses it from the key (SHA-384 for
# P-384, SHA-512 for P-521). So each is tried. One that verifies is enough.
# STOP needs every answer to be that the signature does not match; any other
# answer leaves the bundle unchecked.
verified=false
refused=false
unanswered=false
for hash in sha256 sha384 sha512; do
  # The tlog flag: these bundles are never uploaded to a transparency log.
  if cosign verify-blob --key "$key" --signature "$work/signature" \
    --insecure-ignore-tlog=true --signature-digest-algorithm "$hash" \
    "$work/digest" >"$work/cosign.log" 2>&1; then
    verified=true
    break
  fi
  # cosign exits 1 for every failure. Only the answers below, each a whole
  # "Error: " line, say that the signature does not match. They are those of
  # sigstore v1.11.4, which cosign v3.1.7 uses: ECDSA (ASN.1 and IEEE P1363),
  # RSA and ed25519 keys, then Azure and Vault keys. A GCP key pinned to a
  # version puts its own words in front. An unreachable KMS, a bad key path or
  # an unsupported cosign says nothing about the bundle. Neither does an answer
  # that could also come from the service or the key, so some malformed
  # signatures sent to a KMS end there too (Azure's "parsing signature").
  said=other
  while IFS= read -r line; do
    # Vault's words for an ed25519 key asked to use a hash it cannot: that
    # try says nothing either way, and the others stand.
    if [ "$line" = "* failed to parse item: failed to parse batch item: only Pure Ed25519 signatures supported, prehashed must be false" ]; then
      said=nothing
      continue
    fi
    answer=${line#"Error: "}
    [ "$answer" != "$line" ] || continue
    case ${answer#"failed to verify for fixed version: "} in
      "invalid signature when validating ASN.1 encoded signature" | \
        "invalid signature when validating IEEE_P1363 encoded signature" | \
        "ecdsa: Invalid IEEE_P1363 encoded bytes" | \
        "crypto/rsa: verification error" | \
        "failed to verify signature" | \
        "failed vault verification")
        said=refused
        ;;
    esac
  done <"$work/cosign.log"
  case $said in
    refused)
      refused=true
      mv "$work/cosign.log" "$work/refused.log"
      ;;
    other)
      unanswered=true
      mv "$work/cosign.log" "$work/unanswered.log"
      ;;
    nothing)
      mv "$work/cosign.log" "$work/unused.log"
      ;;
  esac
done

if [ "$verified" != true ]; then
  if [ "$unanswered" = false ] && [ "$refused" = true ]; then
    cat "$work/refused.log" >&2 || true
    fail "cosign did not verify the signature with this key"
  fi
  # With no unanswered try, no hash could be used: show what was said.
  if [ "$unanswered" = true ]; then
    cat "$work/unanswered.log" >&2 || true
  else
    cat "$work/unused.log" >&2 || true
  fi
  cannot "cosign could not check the signature; its message is above"
fi

# The freeze values are printed as signed: another reader of a manifest with a
# repeated key may show different ones.
echo "OK: assessment-plan.json, assessment-results.json, poam.json and ssp.json, with $frozen, are signed by $key"
# Only now: an OK line that could not be written is no verdict.
result=ok
