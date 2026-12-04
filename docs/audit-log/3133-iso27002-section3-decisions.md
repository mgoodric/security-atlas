# 3133: ISO 27002 section 3 in the Annex A import

- **`detection_tier_actual`: `manual_review`.** Found by an adopter importing the 2026.3 workbook (item U44): 244 requirements instead of 241.
- **`detection_tier_target`: `unit`.** A fixture with 27002 section 3 rows beside sections 5-8 catches it.

## Decisions

1. **Narrow filter, not a per-column code option.** Only the `ISO 27002 2022` column is known to carry non-control rows, and the ticket prefers the narrower fix unless a second column shows the same problem. No new CLI surface.
2. **Scope is the `=A.` spec.** The filter applies when the column is read with prefix `A.` (building Annex A). A standalone `ISO 27002 2022` import is unchanged from `main`, and so is the single-candidate auto-select path.
3. **Allow-list 5-8, not deny-list 3.** The filter keeps leading sections 5, 6, 7 and 8, which are ISO/IEC 27002:2022's control clauses and what Annex A reproduces. It therefore also drops sections 1, 2 and 4. Section 3 is the only one the adopter observed; 1, 2 and 4 hold scope, references and context, none of which are controls. An allow-list stays correct if the workbook adds another non-control row.
4. **The prefix is stripped before the check.** The loader already accepts codes that arrive as `A.x.y`; the check runs on the code without the prefix so such codes are judged by their section, not dropped.
5. **No cleanup mechanism.** Requirements of a `current` version are immutable (`enforce_framework_requirement_immutability`). An install that holds `A.3.0`-`A.3.2` keeps them; the adopter re-imports under a new `--framework-version`.

## Verification

- Unit: `TestLoadSCFWorkbook_CombinesColumnsWithPrefix` has 27002 rows for sections 3, 4, 5, 6, 7 and 8 plus an `A.6.1` cell. It failed before the change (`A.3.0,A.3.1,A.3.2` present) and passes after.
- Not verified: the 241 count against the real 2026.3 workbook. The file is not in this repo or on this machine.
