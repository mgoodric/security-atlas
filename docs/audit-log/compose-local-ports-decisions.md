# Compose data-store ports

- Ports bind 127.0.0.1 by default, one `_BIND` variable per store, so opening
  MinIO for downloads does not open Postgres.
- Postgres `trust` authentication stays for now. It is written into
  `pg_hba.conf` when the volume is created, so changing the default protects no
  existing install, and it needs passwords in the migrate DSNs. Containers on
  the compose network and processes on the host still connect without one.

detection_tier_actual: manual_review
detection_tier_target: unit
