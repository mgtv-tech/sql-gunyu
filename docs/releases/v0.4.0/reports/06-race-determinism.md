# 06 - Concurrency Race & Determinism Verification Test Report

> Return to main report: [TEST_REPORT.md](../TEST_REPORT.md)

## Basic Information

| Field | Content |
| --- | --- |
| Current Status | `PASS` |
| Execution Time | 2026-11-26 17:12–17:31 PST |
| Git Commit | `41838e6` (including tested workspace changes) |
| Go Version / OS / Arch | `go1.25.10 darwin/arm64` (Darwin 25.5.0 arm64) |

## Test Objectives & Acceptance Criteria

- `make test-race` passes completely with **0 Data Races, 0 Deadlocks, 0 Failures**.
- Critical focus on shared state components: generic bounded LRU cache, MySQL `table_cache` / `table_cache_flight` / `analysis_stats_cache` / `optimization_cache`, PostgreSQL catalog, and HypoPG provider isolation.
- Determinism verification: repeated executions with identical inputs produce identical outputs; shuffling relation, candidate index, or statistics input ordering does not alter final diagnostic and recommendation ordering (no dependencies on Go map iteration order, system time, or unseeded random numbers).

## Standard Execution Commands

```bash
# 1. Standard Race gate (defined in Makefile)
make test-race

# 2. Supplementary race detection across public layers and internal cache packages
go test -race ./pkg/analysis/... ./pkg/i18n/... ./internal/... -count=1

# 3. Determinism specialized regression (repeated iterations confirming output stability)
go test -v ./pkg/mysql/optimizer -run 'Determinis|Stable|Order' -count=5
go test -v ./pkg/postgresql/optimizer -run 'Stable|Determinis' -count=5

# 4. Cache / Flight / Concurrency isolation specialized verification
go test -race -v ./internal/cache ./pkg/mysql/db -run 'Cache|Flight|Concurrent|Race|LRU' -count=1
```

## Execution Results Summary

| Check Item | Command | Status | Failures / Race Alarms | Duration | Notes |
| --- | --- | --- | --- | --- | --- |
| MySQL & PG Core Packages Race | `make test-race` | `PASS` | 0 failures / 0 Race / 0 Skip | `403.95s` | 8,968 tests and subtests passed |
| Public Layer & Internal Packages Race | `go test -race ./pkg/analysis/... ./pkg/i18n/... ./internal/... -count=1` | `PASS` | 0 failure events / 0 Race / 0 Skip | `18.68s` | 577 tests and subtests passed |
| MySQL Determinism Rerun (`-count=5`) | `go test -v ./pkg/mysql/optimizer -run 'Determinis\|Stable\|Order' -count=5` | `PASS` | 0 failure events / 0 Race / 0 Skip | `1.78s` | 430 tests and subtests passed |
| PG Determinism Rerun (`-count=5`) | `go test -v ./pkg/postgresql/optimizer -run 'Stable\|Determinis' -count=5` | `PASS` | 0 failure events / 0 Race / 0 Skip | `2.86s` | 675 tests and subtests passed |
| Cache & Flight Concurrency Race | `go test -race -v ./internal/cache ./pkg/mysql/db -run 'Cache\|Flight\|Concurrent\|Race\|LRU' -count=1` | `PASS` | 0 failure events / 0 Race / 0 Skip | `7.09s` | 158 tests and subtests passed |

## Detailed Evidence & Anomaly Analysis

- **Race Alarm Records**: 0 Data Races, 0 failures, 0 Skips.
  - Note: When linking the `libpg_query` CGO test binary on macOS, the system linker outputs a known non-fatal warning `ld: warning: ... has malformed LC_DYSYMTAB`, which does not affect compilation or test results.
- **Cache Isolation & Flight Concurrency Reuse Test Observations**:
  - `internal/cache`: 12 tests including `TestCacheConcurrentOperations`, `TestCacheSnapshotRevisionDoesNotIncludeLaterWrites`, `TestCacheWeightRunsOutsideLockAndPanicDoesNotDeadlock` all passed under `-race`.
  - `pkg/mysql/db`: 146 tests and subtests including `TestPrecomputedSnapshotFingerprintZeroLockConcurrentReads`, `TestBuildAnalysisVirtualIndexCoalescesConcurrentCallers`, `TestAgentAnalysisBorrowsSamplesWithoutExposingCacheData`, `TestConcurrentBorrowedAnalysisFingerprints`, `TestDBContextConcurrentUpgradeHasNoDataRace`, `TestSampleMatchCacheConcurrentRace`, `TestTableInfoLayeredCache_ConcurrentReadersReceiveIndependentCopies`, `TestTableInfoLayeredCache_ConcurrentLoadAndInvalidateRace`, and `TestZeroRowSampleCacheConcurrentSingleflightAndGettersNoRace` all passed under `-race`.
- **Determinism Observations**:
  - MySQL side: covered `TestDiagnosticCoordinatorIsDeterministic`, `TestDiagnosticCoordinatorCrossRelationMergeIsOrderIndependent`, `TestGlobalSearchGreedyIndependentOfCandidateIDOrder`, `TestGlobalSearchTieBreakIsOrderIndependent`, `TestPublicReportDeterministicAcrossSuggestionIDs`, `TestGlobalSearchDeterministicAcrossSuggestionIDs`, `TestOptimizeResultSortUsesStableSemanticTieBreakers`, etc., passing consistently across 5 consecutive rounds.
  - PostgreSQL side: covered `TestCatalogRulesMissingOrAmbiguousBindingAndDeterminism`, `TestWhereIndexStableLocalizedAndConcurrent`, `TestQueryDMLRulesDeterministicLocalizedAndRegistryIntegrated`, `TestQueryExpressionRulesAreDeterministicAndLocalized`, `TestQueryGroupingRulesDeduplicateAndExportStableOrder`, `TestRuntimeRulesDeterministicAndReadOnly`, `TestSpecialIndexDeterminismAndLiteralIndependence`, etc., passing consistently across 5 consecutive rounds.
- **Key Output Excerpts**:

```text
# make test-race
?   	git.imgo.tv/ft/sql-gunyu/pkg/mysql/internal/reqtrace	[no test files]
?   	git.imgo.tv/ft/sql-gunyu/pkg/mysql/internal/analysisctx	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale	1.035s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper	1.051s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain	1.199s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser	1.109s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation	1.023s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg	1.042s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db	2.061s
?   	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/locale	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain	1.179s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile	1.019s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/db	11.264s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser	10.681s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/mysqlfixture	11.958s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/dynamic	4.241s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/static	16.831s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	53.574s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/testkit	64.000s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	71.448s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost	243.407s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql	311.533s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer	401.054s
real 403.95

# go test -race ./pkg/analysis/... ./pkg/i18n/... ./internal/... -count=1
?   	git.imgo.tv/ft/sql-gunyu/internal/analysisinput	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/analysis/logicalir	1.056s
ok  	git.imgo.tv/ft/sql-gunyu/internal/mysqltestenv	1.1s
ok  	git.imgo.tv/ft/sql-gunyu/internal/cache	1.111s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/i18n	1.276s
ok  	git.imgo.tv/ft/sql-gunyu/internal/mysqltestworkload	1.279s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/analysis	1.542s
ok  	git.imgo.tv/ft/sql-gunyu/internal/analysisreport	1.6989999999999998s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv	1.092s
ok  	git.imgo.tv/ft/sql-gunyu/internal/testdbversion	1.039s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	12.135s
real 18.68
```

## Conclusion & Backfill Summary

- **Section Conclusion**: `PASS` (Full `make test-race` completed in 403.95s, 8,968 tests and subtests passed)
- **Highlights Synchronized to Main Report**:
  - Gate matrix item `06` is `PASS`;
  - Public layer and internal cache concurrency suites passed with 0 Skips;
  - 5 rounds of determinism tests for MySQL and PostgreSQL all passed.
