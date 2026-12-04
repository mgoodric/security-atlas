# #3125 — SOC2_CROSSWALK: skip or replace the bundled SOC 2 crosswalk: decisions log

detection_tier_actual: none
detection_tier_target: none

## D1 — A BYO `SCF_CATALOG` does not change the default

The ticket recommended no; taken as given. With your own SCF release the bundled crosswalk is still imported unless `SOC2_CROSSWALK` says otherwise. Reason: the bundled edges bind in the sample release, which the bootstrap loads beside a BYO release (#3061) and re-binds afterward, so the stock install and a BYO-release install behave alike, and the choice to drop or replace edges stays a visible, explicit setting rather than a side effect of another variable.

## D2 — The converge pass keeps excluding the bundled file in every mode

`converge-crosswalks --exclude soc2-tsc-2017.yaml` is unchanged (the name now comes from `SOC2_BUNDLED_NAME`). With `none` or a BYO file the exclude names a file that was not imported; the exclude only stops the converge pass from re-importing the bundled file, which is what an adopter who opted out needs. The first-install hint block still lists the other bundled crosswalks and still skips the SOC 2 file, since an adopter who chose `none` or their own file does not want a command to import the bundled one. Under `none` the `soc2` row never exists, so "first install" is true on every boot and the hint repeats each time. That is noise, not a fault; the detection is unchanged on the default path, and a stub test cannot see it because the stub `psql` always answers 0.

## D3 — A missing `SOC2_CROSSWALK` file is an error

A path that does not exist stops the bootstrap with a message that names `none`. Skipping silently would leave the stock controls with no SOC 2 edges and no hint why.

## D4 — The phase lives in `crosswalks.sh`

Extracted from `bootstrap.sh` (same pattern as `pg-conn.sh` and `http-endpoint.sh`) so `scripts/crosswalks_test.sh` can run it against stub `atlas-cli` and `psql`. The stub test checks the switch itself: no `import-crosswalk` call under `none`, the named file only under a path, and the bundled file with the same argv as on `main` by default. It does not run Postgres. `TestBYOBootstrap_SOC2CrosswalkNoneLeavesNoSOC2Framework` (integration) plays the rest of the bootstrap with no SOC 2 import, on a default and a BYO release, through the stock control upload and `policy seed-stock`, and finds no `soc2` row; so `none` neither breaks boot nor gets the row from another step. `TestBYOBootstrap_SOC2CrosswalkPathReplacesTheBundledFile` imports a crosswalk lacking one bundled requirement and finds no edge for it. The edge compose file takes none of the bootstrap variables (it has no bind mount), so it gets no `SOC2_CROSSWALK` either.
