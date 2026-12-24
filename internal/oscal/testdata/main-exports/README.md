# Exports made on main (#3420)

One `cosign-kms` export per key type and hash, written and verified by the code
of commit ad0cc3fca, the last one that signed with the deprecated cosign flags.
Each directory holds a manifest and a public key. The four documents are the
ones `fourDocuments()` returns; the manifest holds their hashes.
The private keys were not kept.

`p256-sha256`, `p384-sha384`, `p521-sha512`, `rsa3072-sha256` and `ed25519`
were signed by that commit's `cosign.Client` with cosign v3.1.7. The others
carry a hash that cosign v3.1.7 does not choose, so they were signed with Go's
crypto libraries, standing in for an older cosign with a KMS.

Do not regenerate them with newer code: they show that old exports still verify.
