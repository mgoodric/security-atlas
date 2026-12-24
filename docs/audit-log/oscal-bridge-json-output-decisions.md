# OSCAL bridge JSON output: decisions

- detection_tier_actual: none
- detection_tier_target: none

## D1. The bridge owns its output encoding

`_oscal_json` in `oscal-bridge/atlas_oscal_bridge/serializer.py` is the one
place a model becomes bytes: trestle's `oscal_dict()` followed by the standard
library `json`. Aliases, omitted fields and date text still come from trestle,
so the bytes match its compact output for the documents the bridge exports.
`tests/test_json_output.py` holds that equality and fails if bridge code calls
trestle's serializer.

The two encoders may write very large or very small floating-point numbers
differently. No exported field is written as a JSON number.

## D2. Unwritable values are invalid arguments

Non-finite numbers and lone surrogates raise `SerializeError`, which the three
serialize RPCs return as `INVALID_ARGUMENT`. The Go exporter still reports any
bridge error as `ErrBridgeUnavailable`; that mapping is unchanged.

## D3. Signatures

The bundle signature covers a digest of each member's stored bytes.
Verification reads those bytes and does not re-encode them, so bundles signed
earlier verify as before.
