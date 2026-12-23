# 3293: stream the backup dump — decisions log

Build-time calls made while moving the backup, and its restore check, off
whole-artifact `[]byte` buffers. The dump text is unchanged, so backup files
written before this change verify and restore as they did.

## Decisions

### D1 — `Target.Put` takes a producer callback, not a reader

`Put(ctx, name, write func(io.Writer) error)`. The dump's error is the
callback's return value, so a target cannot confuse it with end of input. An
`io.Pipe` or `io.Reader` design has that trap: a dropped database connection
surfaces as an error wrapping `io.ErrUnexpectedEOF`, which some readers treat as
a normal end and publish a truncated artifact.

**Confidence:** high.

### D2 — Hand-written multipart upload for S3

`feature/s3/manager` is deprecated and `feature/s3/transfermanager` would be a
new dependency. The upload is sequential with one 16 MiB part buffer, so the
object appears only on `CompleteMultipartUpload`, which is sent only after a
clean dump. It declares CRC32 and echoes each part's checksum at completion, as
the SDK's uploader does. A failed sidecar write deletes the object. 16 MiB x 10,000 parts caps an artifact at about 156 GiB.

**Confidence:** high. **Revisit:** if a dump approaches the cap.

### D3 — What "check the hash, then rename" means per target

Local: write to a `.partial` file, fsync, re-read it and compare sha256, write
the sidecar, rename. S3: there is no rename; an incomplete multipart upload is
not an object, and the SDK checksums each request. The object is not read back
after upload (it would double egress on every backup); the restore check
compares its sha256 before replaying it.

**Confidence:** medium-high.

### D4 — The restore check reads the artifact twice

Once to hash it, so a bad artifact is rejected before any replay (slice 510
D7), and once to replay it. The second pass hashes again and commits only on a
match. Spooling to local disk was rejected: it needs free space the size of the
dump on a host that may only have the S3 bucket.

**Confidence:** high.

### D5 — A small SQL splitter in place of one `Exec`

`splitSQL` handles only what `Dump` writes: `'...'`, `E'...'`, `"..."` and `--`
comments. Statements are sent in batches of about 1 MiB inside one transaction,
which keeps the single-transaction behaviour of the old one-message replay. A
dump that gains dollar quoting or block comments must extend the splitter; the
restore check would fail loudly until it did.

**Confidence:** high.

### D6 — Abandoned partial files are removed after an hour

A process killed mid-dump leaves a `.partial` file that rotation never sees. The
next local `Put` removes ones untouched for an hour.

**Confidence:** high.

## Not changed

The dump still reads each table with its own query rather than from one
snapshot, as before. Writing now happens while tables are read, so a slow target
lengthens the dump.

## Detection-tier classification

- `detection_tier_target`: integration
- `detection_tier_actual`: manual_review — the memory use was found reviewing
  #3289, not by a test. `TestBackupVerifyMemoryIsBounded` now covers it.

## Measurement

`TestBackupVerifyMemoryIsBounded`, cross-compiled for Linux and run in a
container with `--memory=256m --memory-swap=256m`, against Postgres and MinIO in
separate containers. One run is a backup followed by the restore check.

| Code | Target | Artifact | Peak heap growth | Result         |
| ---- | ------ | -------- | ---------------- | -------------- |
| main | local  | -        | -                | OOM-killed     |
| main | s3     | -        | -                | OOM-killed     |
| this | local  | 1134 MiB | 21, 29 MiB       | passed, no OOM |
| this | local  | 2269 MiB | 34 MiB           | passed, no OOM |
| this | s3     | 1134 MiB | 51, 56, 57 MiB   | passed, no OOM |
| this | s3     | 2269 MiB | 64 MiB           | passed, no OOM |
| this | s3     | 4539 MiB | 59 MiB           | passed, no OOM |

The "main" rows were seeded with 1 GiB. With 64 MiB seeded (71 MiB artifact)
and no tight limit, main's heap grew 213 MiB (local) and 236 MiB (s3), which
fails the test's 96 MiB bound.

The local runs' cgroup peak reached the 256 MiB limit with no OOM kill; this is
inferred to be reclaimable page cache from file I/O, given the heap figures. The
s3 cgroup peak stayed under 90 MiB.

S3 was exercised against MinIO only, not AWS.

A backup written by main's code was verified and restored by this code.
