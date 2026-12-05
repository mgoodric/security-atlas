# #3126 — Load the sample SCF release only when something pins to it: decisions log

detection_tier_actual: manual_review
detection_tier_target: unit

The crosswalk-path hard-fail, the file classification and the re-bind gate (D2, D3) were found in review, not by a test.

## D0 — When the gate cannot tell, it skips

Loading the sample is permanent (only SQL removes it): that is the #3126 bug. A sample skipped when it was needed fails loudly: `import-crosswalk` and `seed-stock` refuse an unloaded declared release (#1774), and recovery is one `import-scf --keep-current` plus a re-run. Every ambiguity below resolves toward skipping.

## D1 — Stock policies are not a gate input

The ticket asked for a definition of "stock policies are being seeded". Bootstrap does not seed them: no phase of `bootstrap.sh` reads `policies/stock`; the only caller of `seed.Seed` is `cmd/atlas-cli/cmd_policies.go` (plus `atlas-cli demo`, `internal/demoseed`). So the question is decidable from bootstrap's own inputs, and the answer is "never". On a BYO install with no controls and `SOC2_CROSSWALK=none`, `seed-stock` refuses until the operator loads the sample (`internal/policy/seed/seed.go`, #1774), which fails closed. The refusal text now names `--keep-current`, since following it without the flag would make the sample the current release. `docs/SELF_HOSTING.md` gives the exact compose recovery command.

## D2 — A SOC 2 crosswalk path pins only when the real loader says so

`import-crosswalk` fails when its declared `scf_release` is not loaded, which stops boot under `set -eu`. Three review rounds showed that any shell line-matcher (sed, then awk) reads some YAML differently from yaml.v3: quote forms, duplicate keys, scalar continuation, CR handling. Decision (Matt, after the third block): do not parse YAML in shell. A new `atlas-cli catalog crosswalk-release <path>` loads the file through `soc2import.Load` (the loader `import-crosswalk` uses, including its validation and, for `.xlsx`, the workbook reader) and prints only the release. The gate pins only when it exits 0 and prints exactly the sample's release; any error, empty output or other value skips. The parse cases (every must-skip and must-pin from the reviews) are Go tests in `cmd/atlas-cli/cmd_catalog_crosswalk_release_test.go`; `scripts/crosswalks_test.sh` checks only the gate's exit-code and output handling against a stub that does not fake a parse. A file the loader rejects (failed validation) cannot pin; `import-crosswalk` would reject it too. A `.xlsx` workbook pins when its `SCF <release>` sheet names the sample (the real reader decides). An older atlas-cli without the subcommand exits 0 and prints its help; the exact compare skips it (shell test with multi-line help output).

## D3 — The final re-bind import keys on the sample being in the database

The re-import that re-binds stock content runs when `BYO_CATALOG=1` and `test-2026.3` is in `framework_versions` (`sample_release_loaded`), not on this boot's decision. An install whose sample an earlier boot loaded still re-binds on a boot that skips the load, and converge re-imports into the sample on every boot.

## D4 — The first-install hint prints the sample load command when it is not loaded

The other bundled crosswalks declare `test-2026.3`, so they fail on an install that skipped it. When the sample is not in the database the hint prints `import-scf --keep-current` first (compose form in a container, plain form outside), then the existing `import-crosswalk` lines.

## D5 — The gate lives in `crosswalks.sh`

`sample_release_needed`, `sample_release_loaded` and `sample_release_name` (a read of the bundled sample's own JSON `release_version`, a file this repo ships) sit beside `import_soc2_crosswalk` so `scripts/crosswalks_test.sh` can source and test them. AC1 and AC2 were measured by running the real `bootstrap.sh` phases 1-3 on scratch Postgres: no controls plus `SOC2_CROSSWALK=none` leaves only `byo-1 current 20` (main also leaves `test-2026.3 legacy 98`); BYO plus the stock controls loads the sample as legacy beside the BYO release. Phase 5b (control upload) needs a running atlas server and was not run.
