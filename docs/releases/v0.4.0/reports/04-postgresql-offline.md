# 04 - PostgreSQL Offline Acceptance & Source Coverage Ledger Test Report

> Return to main report: [TEST_REPORT.md](../TEST_REPORT.md)

## Basic Information

| Field | Content |
| --- | --- |
| Current Status | `PASS` |
| Execution Time | 2026-11-26 17:22–17:24 PST |
| Git Commit | `41838e6` (including tested workspace changes) |
| Go / CGO Compiler Version | `go1.25.10 darwin/arm64` / `Apple clang version 17.0.0 (clang-1700.6.3.2)` |
| Fixture Baseline Version | `PG 17.10` |

## Test Objectives & Acceptance Criteria

- All sub-suites of `make test-postgresql-offline` pass with **0 unexpected Skips**.
- 49 `PG-IDX-*` index recommendation test cases and 112 canonical test cases (including 45 PG-specific syntax cases) pass offline validation.
- PG `17.10` native plan fixture replay passes, with correct rejection (no silent fallback) upon cross-version mismatch.
- `make test-postgresql-source-coverage` passes: all 483 MySQL scenarios, 51 canonical cases, and MySQL Go tests have valid ownership in `tests/postgresql/source_coverage/*.json`, with zero missing, duplicate, or unclassified items.
- Truthfully tally and disclose the current counts of covered (`ported` / `existing_pg`), `capability_gap`, `out_of_scope`, and `mysql_only`.

## Standard Execution Commands

```bash
# 1. PostgreSQL offline aggregate gate
make test-postgresql-offline

# 2. PostgreSQL source coverage ledger and HypoPG scope full offline tests
make test-postgresql-source-coverage

# 3. Safety helpers and bulkload offline contracts
go test ./internal/postgresqltestworkload ./internal/postgresqltestenv ./tests/postgresql/bulkload -count=1

# 4. Perform itemized counting and 0-skip audit across all 10 sub-stages using go test -json
```

## Execution Results Summary

> Note: Test case format is `Top-level tests (total subtests) / Failed / Skipped`, measured via `go test -json -count=1`.

| Sub-stage | Command | Status | Test Cases / Fail / Skip | Duration | Notes |
| --- | --- | --- | --- | --- | --- |
| Static Rules | `make test-postgresql-static` | `PASS` | `36 (1,150) / 0 / 0` | `23.93s` | Covers `pkg/postgresql` and `pkg/postgresql/optimizer` static rules |
| EXPLAIN Decoding | `make test-postgresql-explain` | `PASS` | `17 (81) / 0 / 0` | `1.59s` | |
| Metadata / Catalog | `make test-postgresql-metadata` | `PASS` | `54 (118) / 0 / 0` | `2.54s` | |
| Dynamic Rules | `make test-postgresql-dynamic` | `PASS` | `3 (13) / 0 / 0` | `4.03s` | |
| Advisor (49 `PG-IDX-*`) | `make test-postgresql-advisor` | `PASS` | `3 (57) / 0 / 0` | `3.28s` | Golden + PlanMatrix (49 `PG-IDX-*`) + input order stability |
| HypoPG What-If Golden | `make test-postgresql-whatif` | `PASS` | `30 (76) / 0 / 0` | `8.77s` | Public contract Golden and `native_hypopg` single-session isolation |
| PG17 Fixture Replay | `make test-postgresql-fixtures` | `PASS` | `2 (114) / 0 / 0` | `4.36s` | 112 PG17.10 canonical cases replay + cross-version rejection |
| SQL Diversity Regression | `make test-postgresql-diversity` | `PASS` | `24 (144) / 0 / 0` | `8.90s` | Covers diversity across 4 packages, relation catalogs, and literal regressions |
| Source Coverage Ledger & Scopes | `make test-postgresql-source-coverage` | `PASS` | `811 (5,021) / 0 / 0` | `13.20s` | 13 packages (incl. 2 with no test files), `TestSourceCoverageInventory` fully passed |
| Safety Helpers & Bulkload | `go test ./internal/postgresqltestworkload ./internal/postgresqltestenv ./tests/postgresql/bulkload -count=1` | `PASS` | `55 (412) / 0 / 0` | `1.84s` | Includes environment safety validation and bulkload schema contracts |

- Aggregate entrypoint `make test-postgresql-offline`: exit code `0` (all 9 sub-targets passed).
- Aggregate entrypoint `make test-postgresql-source-coverage`: exit code `0`.

## Source Coverage Ledger Statistics

Source: `tests/postgresql/source_coverage/*.json` (12 ledger files totaling **1,997** mapping records, verified by `TestSourceCoverageInventory` with zero missing, duplicate, or unclassified entries).

| Classification (`classification`) | Count | Percentage | Breakdown by Source Kind (`source_kind`) | Notes |
| --- | --- | --- | --- | --- |
| `ported` | `955` | `47.8%` | `go_test`: 456 / `scenario`: 450 / `canonical`: 49 | Ported to PostgreSQL with offline/live database evidence |
| `existing_pg` | `56` | `2.8%` | `go_test`: 56 | Native equivalent test coverage already in PostgreSQL (together with `ported` totaling **1,011** covered, **50.6%**) |
| `capability_gap` | `333` | `16.7%` | `go_test`: 324 / `scenario`: 9 | Uncovered capability gaps (transparently disclosed under main report risks) |
| `out_of_scope` | `415` | `20.8%` | `go_test`: 415 | Reviewed and confirmed as out-of-scope entries (MySQL internal cost model, optimization cache, index matrix, etc.) |
| `mysql_only` | `238` | `11.9%` | `go_test`: 212 / `scenario`: 24 / `canonical`: 2 | Test cases applicable solely to MySQL dialect features (e.g., `FORCE INDEX`, MySQL-specific syntax/decoding) |
| **Total** | **1,997** | **100.0%** | `go_test`: 1,463 / `scenario`: 483 / `canonical`: 51 | Fully aligned with 483 MySQL scenarios, 51 canonical cases, and MySQL Go tests manifest |

**`capability_gap` (333 entries) Primary Distribution Files**:
- `infrastructure_go.json`: 94
- `static_optimizer_go.json`: 69
- `optimizer_cost_go.json`: 56
- `public_optimizer_go.json`: 55
- `cost_planbench.json`: 20
- `foundation_go.json`: 17
- `explain_go.json`: 7, `mysql_index_matrix_cost.json`: 6, `dynamic_shared_live.json`: 5, `static_canonical.json`: 4

## Detailed Evidence & Anomaly Analysis

- **Failures / Warnings**: 0 failures, 0 warnings.
- **Skip Audit**: All 10 sub-stages verified via `go test -json` as **0 Skip**, strictly satisfying the offline zero-skip requirement.
- **Key Output Excerpts**:

```text
$ make test-postgresql-offline
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	1.7069999999999999s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	2.233s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain	0.023s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db	0.473s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	0.026s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	0.029s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	0.078s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg	0.017s
ok  	git.imgo.tv/ft/sql-gunyu/tests/postgresql	0.051s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	0.099s
ok  	git.imgo.tv/ft/sql-gunyu/tests/postgresql	0.07s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	0.098s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	0.111s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	0.311s

$ make test-postgresql-source-coverage
?   	git.imgo.tv/ft/sql-gunyu/internal/analysisinput	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/analysis	0.049s
ok  	git.imgo.tv/ft/sql-gunyu/internal/analysisreport	0.104s
?   	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/locale	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain	0.04s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db	0.499s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	1.927s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile	0.014s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg	0.035s
ok  	git.imgo.tv/ft/sql-gunyu/tests/postgresql	0.115s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser	0.353s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	3.776s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	5.561s

$ go test ./internal/postgresqltestworkload ./internal/postgresqltestenv ./tests/postgresql/bulkload -count=1
ok  	git.imgo.tv/ft/sql-gunyu/tests/postgresql/bulkload	0.014s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv	0.019s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	0.569s
```

## Conclusion & Backfill Summary

- **Section Conclusion**: `PASS`
- **Highlights Synchronized to Main Report**:
  - Item 04 (PostgreSQL Offline Acceptance & Source Coverage Ledger) passed all 10 sub-stages with **0 failures and 0 Skips**;
  - `source_coverage` ledger with 1,997 entries fully verified: 1,011 covered (`ported` 955 + `existing_pg` 56), 333 `capability_gap`, 415 `out_of_scope`, 238 `mysql_only`.
