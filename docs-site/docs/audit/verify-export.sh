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
      echo "STOP, do not trust this bundle" >&2
      exit 1
      ;;
    *)
      echo "could not check this bundle; do not rely on it until a run ends in OK" >&2
      exit 2
      ;;
  esac
}
trap finish EXIT

# The bundle failed a check.
fail() {
  result=bad
  echo "$*" >&2
  exit 1
}

# The check itself could not be made.
cannot() {
  echo "$*" >&2
  exit 2
}

for tool in jq sha256sum cosign; do
  command -v "$tool" >/dev/null || cannot "$tool is not installed"
done

[ $# -eq 2 ] || cannot "usage: bash verify-export.sh <bundle-directory> <public-key>"
bundle=$1
key=$2
[ -n "$key" ] || cannot "no public key given"
[ -d "$bundle" ] || cannot "the bundle directory does not exist or is not a directory"

manifest=$bundle/manifest.json
[ -f "$manifest" ] || cannot "no manifest.json in the bundle directory"
[ -r "$manifest" ] || cannot "cannot read manifest.json"
jq -e -s 'length == 1 and (.[0] | type == "object")' "$manifest" >/dev/null ||
  fail "manifest.json is not one JSON object"
# With each of the four names matched once below, this leaves no room for more.
jq -e '.members | type == "array" and length == 4' "$manifest" >/dev/null ||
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
    jq -e '.revision_hash | type == "string" and length == 64 and (test("[^0-9a-f]") | not)' \
      "$manifest" >/dev/null || fail "revision_hash is not 64 hex characters"
    revision_hash=$(jq -r .revision_hash "$manifest" | tr -d '\r')
    echo "freeze_revision:$revision:$revision_hash" >>"$work/lines"
    frozen="freeze_revision $revision (revision_hash $revision_hash)"
    continue
  fi
  file=$bundle/$name
  [ -f "$file" ] && [ ! -L "$file" ] || fail "$name is missing or is not a regular file"
  hash=$(sha256sum <"$file" | cut -d' ' -f1)
  [[ $hash =~ $hex64 ]] || cannot "could not hash $name"
  jq -e --arg name "$name" --arg hash "$hash" \
    '[.members[]? | select(.filename == $name) | .sha256] == [$hash]' \
    "$manifest" >/dev/null || fail "$name does not match the hash in manifest.json"
  echo "$name:$hash" >>"$work/lines"
done

digest=$(sha256sum <"$work/lines" | cut -d' ' -f1)
[[ $digest =~ $hex64 ]] || cannot "could not compute the digest"

jq -e '.signature.mode == "cosign-kms"' "$manifest" >/dev/null ||
  cannot "not a cosign-kms bundle; this script cannot verify it (see atlas oscal verify)"
jq -e --arg digest "$digest" '.signature.digest == $digest' "$manifest" >/dev/null ||
  fail "the documents or the freeze revision differ from what was signed"
jq -e '.signature.signature | type == "string" and length > 0 and (test("[^A-Za-z0-9+/=]") | not)' \
  "$manifest" >/dev/null || fail "the signature is missing or is not base64"
jq -r .signature.signature "$manifest" | tr -d '\r\n' >"$work/signature"

# cosign gets the raw bytes of the digest computed above.
for ((i = 0; i < 64; i += 2)); do
  printf "\\x${digest:i:2}"
done >"$work/digest"
[ "$(wc -c <"$work/digest")" -eq 32 ] || cannot "could not write the digest"

# The tlog flag: these bundles are never uploaded to a transparency log.
cosign verify-blob --key "$key" --signature "$work/signature" \
  --insecure-ignore-tlog=true "$work/digest" >"$work/cosign.log" 2>&1 || {
  cat "$work/cosign.log" >&2
  # cosign exits 1 for every failure. Only these whole lines, its answers for a
  # signature that does not match, say anything about the bundle. An
  # unreachable KMS, a bad key path or an unsupported cosign says nothing.
  while IFS= read -r line; do
    case $line in
      "Error: invalid signature when validating ASN.1 encoded signature" | \
        "Error: ecdsa: Invalid IEEE_P1363 encoded bytes" | \
        "Error: crypto/rsa: verification error" | \
        "Error: failed to verify signature")
        fail "cosign did not verify the signature with this key"
        ;;
    esac
  done <"$work/cosign.log"
  cannot "cosign could not check the signature; its message is above"
}

# The freeze values are printed as signed: another reader of a manifest with a
# repeated key may show different ones.
echo "OK: assessment-plan.json, assessment-results.json, poam.json and ssp.json, with $frozen, are signed by $key"
# Only now: an OK line that could not be written is no verdict.
result=ok
