# #3126 — Load the sample SCF release only when something pins to it: decisions log

detection_tier_actual: manual_review
detection_tier_target: unit

The crosswalk-path hard-fail (D2) was found in review, not by a test.

## D1 — Stock policies are not a gate input

The ticket asked for a definition of "stock policies are being seeded". Bootstrap does not seed them: no phase of `bootstrap.sh` reads `policies/stock`. The callers are the operator-run `atlas-cli policy seed-stock` (`cmd/atlas-cli/cmd_policies.go`) and `atlas-cli demo` (`internal/demoseed`). So the question is decidable from bootstrap's own inputs, and the answer is "never". Consequence: on a BYO install with no controls and `SOC2_CROSSWALK=none`, a later `seed-stock` refuses until the operator loads the sample by hand, because a declared release that is not loaded is an error (`internal/policy/seed/seed.go:197`, #1774). Documented in `docs/SELF_HOSTING.md`. The alternative, loading the sample whenever the operator might seed policies later, is the behaviour this ticket removes.

## D2 — A SOC 2 crosswalk path counts when it declares the sample's release

`import-crosswalk` fails when its declared `scf_release` is not loaded (#1774), and `import_soc2_crosswalk` returns 1 under `set -eu`, which would stop boot. So a path does not skip the gate by being a path: a YAML file whose top-level `scf_release:` line names the sample's release (read from `scf-sample.json`) loads the sample. A non-YAML file (a workbook names its release in a sheet) is not read and always loads the sample, the safe side. `none` never counts.

## D3 — The final re-bind import is gated on the sample having loaded

`BYO_CATALOG` still marks a BYO install; the re-import that re-binds stock content runs only when `SAMPLE_LOADED=1`, since with no sample there is nothing to move and the "re-binding stock content" log line would be false.

## D4 — The printed `import-crosswalk` hint is unchanged

On a first install the bootstrap still prints the other bundled crosswalk commands. They declare `test-2026.3`, so on an install that skipped the sample they fail until it is loaded. Left as is: the fix belongs with the hint's own ticket, not this gate.

## D5 — The gate lives in `crosswalks.sh`

`sample_release_needed` sits beside `import_soc2_crosswalk` so `scripts/crosswalks_test.sh` can source and test it. AC1 was measured by running the real `bootstrap.sh` phases 1-3 on scratch Postgres against a BYO catalog, main against the branch (main: `byo-1 current 20` plus `test-2026.3 legacy 98`; branch: `byo-1 current 20` only).
