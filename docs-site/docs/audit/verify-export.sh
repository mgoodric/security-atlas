#!/usr/bin/env bash
# Verify a cosign-kms security-atlas OSCAL export bundle with stock tools:
# jq, sha256sum and cosign, and openssl (or LibreSSL) for a signature made
# with a hash that cosign does not try for its key.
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
holds '.signature.signature | type == "string" and length > 0 and
    test("\\A(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?\\z")' \
  "$manifest" || fail "the signature is missing or is not base64"
jq -r .signature.signature "$manifest" | tr -d '\r\n' >"$work/signature"

# cosign gets the raw bytes of the digest computed above.
for ((i = 0; i < 64; i += 2)); do
  printf "\\x${digest:i:2}"
done >"$work/digest"
[ "$(wc -c <"$work/digest")" -eq 32 ] || cannot "could not write the digest"

# The manifest holds a detached signature; cosign verifies a Sigstore bundle.
# --ignore-tlog here and the flag below: these signatures are never uploaded
# to a transparency log.
if ! cosign bundle create --artifact "$work/digest" --signature "$work/signature" \
  --key "$key" --ignore-tlog --out "$work/bundle.json" >"$work/cosign.log" 2>&1; then
  cat "$work/cosign.log" >&2 || true
  cannot "cosign could not check the signature; its message is above"
fi

# STOP needs every answer to be that the signature does not match; any other
# answer leaves the bundle unchecked.
verified=
refused=false
unanswered=false

# cosign before v3.1.7 has no --rekor-threshold, and from a public key file it
# tries SHA-256 only, whatever the key.
tlog=--rekor-threshold=0
legacy=false
if ! cosign verify-blob --rekor-threshold=0 --help >/dev/null 2>&1; then
  tlog=--insecure-ignore-tlog=true
  legacy=true
fi

# ask_cosign <key>
ask_cosign() {
  local line answer said=other
  if cosign verify-blob --key "$1" --bundle "$work/bundle.json" "$tlog" \
    "$work/digest" >"$work/cosign.log" 2>&1; then
    verified="cosign"
    return 0
  fi
  # cosign exits 1 for every failure. Only the answers below, each the end of
  # a whole "Error: " line, say that the signature does not match. They are
  # those of sigstore v1.11.4, which cosign v3.1.7 uses: ECDSA (ASN.1 and IEEE
  # P1363), RSA and ed25519 keys, then Azure and Vault keys. A GCP key pinned
  # to a version puts its own words in front. An unreachable KMS, a bad key
  # path or an unsupported cosign says nothing about the bundle. Neither does
  # an answer that could also come from the service or the key, so some
  # malformed signatures sent to a KMS end there too (Azure's "parsing
  # signature").
  while IFS= read -r line; do
    answer=${line#"Error: "}
    [ "$answer" != "$line" ] || continue
    answer=${answer#"failed to verify signature: could not verify message: "}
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
  esac
}

# A detached signature does not record its hash, and cosign tries one per key:
# SHA-256, -384 or -512 by ECDSA curve, SHA-256 for RSA. Signatures from older
# releases hold what the key service chose (Vault: SHA-256). openssl tries the
# others, for
# ECDSA on P-256, P-384 and P-521 and for RSA of 2048 bits or more. Nothing
# else gets a second check.
ask_openssl() {
  local text bits hashes hash
  # An ed25519 key has one way to sign. (LibreSSL cannot read such a key.)
  case $(tr -d '\r\n' <"$work/key.pub") in
    "-----BEGIN PUBLIC KEY-----MCowBQYDK2Vw"*) return 0 ;;
  esac
  command -v openssl >/dev/null ||
    cannot "cosign did not verify the signature, and it may use a hash that cosign does not try for this key; checking that needs openssl, which is not installed"
  text=$(openssl pkey -pubin -in "$work/key.pub" -noout -text 2>"$work/openssl.log") || {
    cat "$work/openssl.log" >&2 || true
    cannot "openssl could not read the public key"
  }
  bits=0
  [[ $text =~ Public-Key:\ \(([0-9]+)\ bit ]] && bits=${BASH_REMATCH[1]}
  case $text in
    *PSS*) return 0 ;;
    *"ASN1 OID: prime256v1"*) hashes="sha384 sha512" ;;
    *"ASN1 OID: secp384r1"*) hashes="sha256 sha512" ;;
    *"ASN1 OID: secp521r1"*) hashes="sha256 sha384" ;;
    *Modulus:*)
      [ "$bits" -ge 2048 ] || return 0
      hashes="sha384 sha512"
      ;;
    *) return 0 ;;
  esac
  [ "$legacy" = false ] || hashes="sha384 sha512"
  openssl base64 -d -A -in "$work/signature" -out "$work/signature.bin" 2>/dev/null || return 0
  for hash in $hashes; do
    if openssl dgst "-$hash" -verify "$work/key.pub" -signature "$work/signature.bin" \
      "$work/digest" >/dev/null 2>&1; then
      verified="openssl with $hash, which cosign does not try for this key"
      return 0
    fi
  done
}

ask_cosign "$key"
if [ -z "$verified" ]; then
  # The public key comes from the key given here, never from the bundle. A key
  # service may try another hash than the key type does, so cosign is asked
  # again with the public key itself.
  if [ -f "$key" ]; then
    cp "$key" "$work/key.pub"
  elif cosign public-key --key "$key" >"$work/key.pub" 2>"$work/public-key.log"; then
    ask_cosign "$work/key.pub"
  else
    cat "$work/public-key.log" >&2 || true
    cannot "cosign could not give the public key of $key; its message is above"
  fi
fi
[ -n "$verified" ] || ask_openssl

if [ -z "$verified" ]; then
  if [ "$unanswered" = false ] && [ "$refused" = true ]; then
    cat "$work/refused.log" >&2 || true
    fail "cosign did not verify the signature with this key"
  fi
  cat "$work/unanswered.log" >&2 || true
  cannot "cosign could not check the signature; its message is above"
fi

# The freeze values are printed as signed: another reader of a manifest with a
# repeated key may show different ones.
echo "OK: assessment-plan.json, assessment-results.json, poam.json and ssp.json, with $frozen, are signed by $key (checked by $verified)"
# Only now: an OK line that could not be written is no verdict.
result=ok
