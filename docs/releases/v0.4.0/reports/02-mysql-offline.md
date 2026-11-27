# 02 - MySQL Offline Acceptance Test Report

> Return to main report: [TEST_REPORT.md](../TEST_REPORT.md)

## Basic Information

| Field | Content |
| --- | --- |
| Current Status | `PASS` |
| Execution Time | 2026-11-26 17:12–17:24 PST |
| Git Commit | `41838e6` (including tested workspace changes) |
| Fixture Baseline Version | `mysql-8.0.45` |

## Test Objectives & Acceptance Criteria

- All stages of `make test-mysql-offline` pass (this target continues running through all stages upon failure, retaining a non-zero exit code).
- All 341 offline declarative scenarios (Static 271 / Dynamic 61 / Analyze 42 expectation groups, totaling 1,099 assertions) pass; 142 live assets undergo asset linting only and are not counted as offline passes.
- Whole-query cost models (Top-N, `EXISTS`, Semi-join Materialization, FirstMatch, grouping domains, sampling prefix estimation) and Golden snapshots (`TestGlobalCostGoldenPlans`, `TestGlobalCostWhatIfGolden`) all pass.
- Cost qualification contracts (`make test-mysql-cost-contracts`) and `stage-test-inventory.json` validation pass.
- Offline replay of 51 canonical fixtures on fixed version MySQL `8.0.45` passes.

## Standard Execution Commands

```bash
# 1. MySQL offline full aggregate gate
make test-mysql-offline

# 2. Layered granular acceptance (for targeted inspection or individual stage logging)
make test-mysql-static
make test-mysql-explain
make test-mysql-metadata
make test-mysql-dynamic
make test-mysql-advisor
make test-mysql-cost
make test-mysql-whatif
make test-mysql-analyze
make test-mysql-cost-contracts
make test-mysql-fixtures

# 3. Sampled statistics and positive recommendation specialized scenarios
make test-mysql-analyze CASE=statistics.sampled
```

## Execution Results Summary

| Sub-stage | Command | Status | Test Cases / Fail / Skip | Duration | Notes |
| --- | --- | --- | --- | --- | --- |
| Static Rule Acceptance | `make test-mysql-static` | `PASS` | 272 passed / 0 failed / 0 Skip | 6.31s | Covers rule families and message validations |
| EXPLAIN Decoding | `make test-mysql-explain` | `PASS` | 251 passed / 0 failed / 0 Skip | 2.25s | Covers 5.7/8.0 decoding and fallback |
| Metadata & Sampling | `make test-mysql-metadata` | `PASS` | 613 passed / 0 failed / 0 Skip | 20.06s | Covers sampling, prefix cardinality, and cache |
| Dynamic Rule Acceptance | `make test-mysql-dynamic` | `PASS` | 66 passed / 0 failed / 0 Skip | 26.96s | Covers dynamic coordination and EXPLAIN rules |
| Index Advisor | `make test-mysql-advisor` | `PASS` | 6 passed / 0 failed / 0 Skip | 14.30s | Covers OR suggestions, prefixes, and scopes |
| Cost Model & Golden Plans | `make test-mysql-cost` | `PASS` | 1266 passed / 0 failed / 0 Skip | 271.54s | Covers whole-query costs: Top-N, EXISTS, Semi-join, etc. |
| What-If Public Report Golden | `make test-mysql-whatif` | `PASS` | 8 passed / 0 failed / 0 Skip | 3.71s | Covers public What-If report snapshots |
| Agent Offline Acceptance | `make test-mysql-analyze` | `PASS` | 43 passed / 0 failed / 0 Skip | 2.82s | Declarative end-to-end Analyze testing |
| Cost Qualification Contracts | `make test-mysql-cost-contracts` | `PASS` | 71 passed / 0 failed / 0 Skip | 4.56s | Validates StageInventory and qualification contracts |
| Fixture Replay (`8.0.45`) | `make test-mysql-fixtures` | `PASS` | 51 / 51 passed / 0 failed / 0 Skip | 1.43s | Replay of full matrix GC-C1~WIN-01 |
| Full Offline Aggregate | `make test-mysql-offline` | `PASS` | 4831 passed / 0 failed / 0 Skip | 230.95s | Contains all MySQL offline packages and replay |

## Detailed Evidence & Anomaly Analysis

- **Declarative Offline Scenarios & Assertion Statistics**:
  - A total of 341 offline scenarios were executed (Static 271 / Dynamic 61 / Analyze 42 expectation groups, with overlapping coverage across suites), with 1,099 assertions and zero failures.
  - 142 live assets were validated strictly as asset lints per rules, injecting no false passes.
- **Fixture Offline Replay Evidence (MySQL 8.0.45)**:
  - All 51 Canonical Workload cases matched expectations and PASSED. Covering joins (GC-J1/J2/J3), aggregations (GC-Q1/Q2/Q3/Q4), ordering (GC-O1/O2), window functions (GC-W1/W2/W3/WIN-01), CTEs (GCX-CTE-01~03/RCTE-01), DML (GCX-DML-01~02), Semi-join/Anti-join, and index merges.
- **Sampled Statistics Specialization (`CASE=statistics.sampled`)**:
  - Executing `make test-mysql-analyze CASE=statistics.sampled` passed smoothly (0.93s), verifying shared synthetic distributions, two-row boundaries, and positive index recommendations under MySQL 8.0.45/8.4.0 protocols.
- **Failures / Warnings**:
  - 0 failures, 0 panics, 0 abnormal skips.

## Conclusion & Backfill Summary

- **Section Conclusion**: `PASS`
- **Highlights Synchronized to Main Report**:
  - MySQL full offline aggregate gate `make test-mysql-offline` and all sub-stages fully green.
  - 341 declarative scenarios and 51 8.0.45 fixtures all replayed successfully; whole-query optimizer Golden plans and cost model contracts completely aligned.
