# SQL GunYu v0.4.0 Release Test Report

> Detailed execution results and evidence for each test are documented in the respective sub-reports.

---

## 1. Release Baseline & Test Environment

### 1.1 Release Version & Change Scope

| Field | Content |
| --- | --- |
| Target Version | `v0.4.0` |
| Release Commit | `41838e6` (including workspace public documentation and contract tests) |
| Baseline Comparison Version | `v0.3.1` |
| Test Window | 2026-11-26 |

**Core Changes in This Release (relative to `v0.3.1`)**:
- **Public Analysis Contract & Reporting**: Unified v2 report structure, five Go severity ranks (0–4) with string labels in JSON, diagnostic policies, and enhanced evidence-preserving percentage/multiplier i18n formatting.
- **MySQL Engine**: Phased Agent lifecycle with lazy loading, whole-query optimizer refactoring, cost modeling for Top-N sort / ordered nested `EXISTS` / Semi-join Materialization / FirstMatch / grouping and prefix sampling, and index recommendation test matrix with qualification validation.
- **PostgreSQL Engine**: Phased Agent lifecycle, native HypoPG-based What-If evaluation pipeline, composite indexes with partial failure recovery, MySQL source coverage ledger (`source_coverage`), and live-database corpus verification.
- **Caching & Infrastructure**: Extracted generic bounded LRU cache, unified Agent cache lifecycles, snapshot fingerprinting, and in-flight concurrency deduplication.
- **Engineering Delivery & Reliability**: MySQL Soak endurance test suite (`tests/soak/mysql`), and Docker MySQL end-to-end Demo (`examples/docker_mysql`).

### 1.2 Toolchain & Build Environments

| Item | Requirement / Tested Value | Notes |
| --- | --- | --- |
| Go Version | Local `go1.25.10` | 07 Soak test and 08 12-concurrency window used `go1.24.13`; 08 1- and 5-concurrency windows used `go1.25.10`; 10 container build used `go1.22.12` |
| OS / Architecture | Local Darwin arm64 (macOS) | 07 and 08 stress tests, and 10 Demo image used Linux ARM64 |
| MySQL Build Variant | `CGO_ENABLED=0` (Pure Go) | Zero-CGO compilation and core tests passed |
| PostgreSQL Build Variant | `CGO_ENABLED=1` (gcc/clang) | Required by native `libpg_query` parser dependency |

### 1.3 Supported Database Version Matrix

> Per [docs/testing.md](../../testing.md): Publicly declared supported versions must strictly align with automated test evidence; versions not verified against live databases must be transparently disclosed under "Unexecuted Test Items".

| Dialect | Declared Support Range | Tested Exact Version | Coverage Mode (Offline / Live / Shadow / HypoPG) | Status |
| --- | --- | --- | --- | --- |
| MySQL 5.7 | Minimum supported version | `5.7.44` (Docker live test) | Init, Smoke, and Matrix passed, including CTE static fallback. Matrix has 1 whitelisted Shadow Skip | `PASS` (03) |
| MySQL 8.0 | MySQL 5.7+ | `8.0.45` (Fixture baseline & live DB), `8.0.46` (live DB) | All 7 live-database sub-stages passed on 8.0.45. 90-minute Soak test passed on 8.0.46 | `PASS` |
| MySQL 8.4 | MySQL 5.7+ | `8.4.13` (Integration), `8.4.10` (Demo) | Init, Smoke, and Matrix passed on 8.4.13, with 1 whitelisted Shadow Skip in Matrix. Demo smoke passed on 8.4.10 | `PASS` (03, 10) |
| PostgreSQL 16 | Officially supported | `16.14` (pinned image) + HypoPG `1.4.5`, `16.16` (floating patch) | Pinned image passed matrix without HypoPG, degradation tests, and strict HypoPG gate; floating patch image passed Smoke | `PASS (Live DB)` |
| PostgreSQL 17 | Officially supported | `17.10` (pinned image) + HypoPG `1.4.5`, `17.12` (floating patch) | Pinned image passed matrix without HypoPG, degradation tests, and strict HypoPG gate; floating patch image passed Smoke | `PASS (Live DB)` |

---

## 2. Test Overview & Gate Matrix

> Status Conventions: `PENDING` (awaiting test), `PASS` (passed), `CONDITIONAL` (conditionally passed with rationale), `FAIL` (failed, release blocking), `NOT RUN` (unexecuted, with reasons and risk assessment).

| No. | Test Category | Tier / Property | Core Execution Entrypoint | Gate Level | Status | Detailed Report |
| --- | --- | --- | --- | --- | --- | --- |
| 01 | Offline Baseline Gate & Public Contract | Offline / Mandatory | `make ci-fast`, `make test-common-contract`, `make test-matrix-lint` | Release Blocking | `PASS` | [01-offline-gate.md](reports/01-offline-gate.md) |
| 02 | MySQL Offline Acceptance | Offline / Mandatory | `make test-mysql-offline`, `make test-mysql-cost`, `make test-mysql-whatif` | Release Blocking | `PASS` | [02-mysql-offline.md](reports/02-mysql-offline.md) |
| 03 | MySQL Live Integration & Index Calibration | Live DB / Opt-in | 8.0.45 via `make test-mysql-live`; 5.7.44 / 8.4.13 via `make mysql-init`, `make test-mysql-smoke`, `make test-mysql-matrix` | Release Mandatory | `PASS` | [03-mysql-live.md](reports/03-mysql-live.md) |
| 04 | PostgreSQL Offline Acceptance & Coverage Ledger | Offline / Mandatory | `make test-postgresql-offline`, `make test-postgresql-source-coverage` | Release Blocking | `PASS` | [04-postgresql-offline.md](reports/04-postgresql-offline.md) |
| 05 | PostgreSQL Live Matrix & HypoPG Gate | Live DB / Opt-in | Pinned images via `make test-postgresql-matrix`, `make test-postgresql-hypopg-missing`, `make test-postgresql-source-coverage-live`; floating patch images via `make test-postgresql-smoke` (PG 16 / 17) | Release Mandatory | `PASS` | [05-postgresql-live.md](reports/05-postgresql-live.md) |
| 06 | Race Concurrency & Determinism | Offline / Mandatory | `make test-race` + deterministic rerun | Release Blocking | `PASS` | [06-race-determinism.md](reports/06-race-determinism.md) |
| 07 | MySQL Endurance Soak Test | Live DB / Opt-in | `go run -tags soak ./tests/soak/mysql ...` | Release Recommended / Key Focus | `PASS` | [07-soak-mysql.md](reports/07-soak-mysql.md) |
| 08 | SQL Analysis API Performance Benchmark | Public API / Single-entry & mixed load | Post-warmup 1- and 5-concurrency calls and 12-concurrency independent retest 30-minute window | Release Baseline | `PASS` | [08-benchmark.md](reports/08-benchmark.md) |
| 09 | Production Safety, Read-Only Boundary & Zero Residue | Comprehensive / Mandatory | Read-only path audit + `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1` + MySQL cleanup audit | Release Blocking | `PASS` | [09-safety-cleanup.md](reports/09-safety-cleanup.md) |
| 10 | Docker Demo End-to-End Smoke & Documentation Consistency | Deliverable / Mandatory | `examples/docker_mysql/smoke.sh`, `web_test.go`, API/OpenAPI/rule documentation cross-check | Release Mandatory | `PASS` | [10-docker-demo-and-docs.md](reports/10-docker-demo-and-docs.md) |

---

## 3. Sub-test Summaries & Acceptance Highlights

### 3.1 Offline Baseline Gate & Public Contract
- **Detailed Report**: [reports/01-offline-gate.md](reports/01-offline-gate.md)
- **Test Scope**:
  - Static Checks: `go vet ./...`, `git diff --check`, `check-no-archive-go` (ensures no orphaned `.go` files in `tests/*/workloads/results/`).
  - Full Offline Unit Tests: `go test ./... -count=1` (verifies zero network, zero DSN, and zero local environment variable dependencies).
  - Public Contract & i18n: `pkg/analysis`, `pkg/i18n`, `internal/testdbversion` (v2 JSON serialization, 5-level severity, Chinese/English and request-level language overrides).
  - Asset & Rule Registration Linting: `make test-matrix-lint`, `make test-mysql-fixture-lint`.
  - Pure Go Build Verification: `CGO_ENABLED=0` builds and tests for `pkg/mysql/...`, `pkg/analysis/...`, and `pkg/i18n/...`.

### 3.2 MySQL Offline Acceptance
- **Detailed Report**: [reports/02-mysql-offline.md](reports/02-mysql-offline.md)
- **Test Scope**:
  - Declarative Offline Scenarios: 341 offline scenarios, grouped into Static (271), Dynamic (61), and Analyze (42) suites with overlapping coverage across suites, totaling 1,099 assertions. An additional 142 live assets were linted only.
  - EXPLAIN / Metadata / Statistics: Supported version decoding, sampling prefix estimation, cache snapshot identity and in-flight deduplication, and zero-row sampling cache.
  - Whole-Query Cost & What-If Golden Plans: `TestGlobalCostGoldenPlans`, `TestGlobalCostWhatIfGolden`, Top-N sort, ordered nested `EXISTS`, Semi-join Materialization, FirstMatch, and grouping domain estimation.
  - Cost Qualification Contracts: `make test-mysql-cost-contracts` (13 `cost.design.*` contracts and integrity of `stage-test-inventory.json`).
  - Fixed-Version Fixture Replay: Offline replay of 51 canonical test cases on MySQL `8.0.45`.

### 3.3 MySQL Live Database Integration, Shadow & Index Calibration
- **Detailed Report**: [reports/03-mysql-live.md](reports/03-mysql-live.md)
- **Prerequisites**: Executed strictly on explicitly authorized, disposable local/isolated MySQL instances; pointing to production or shared environments is strictly prohibited.
- **Test Scope**:
  - Connectivity and audit Smoke (`test-mysql-smoke`) and integration matrix (`test-mysql-matrix`).
  - Shadow MySQL invisible index validation (`test-shadow`).
  - Index design qualification and recording/replay (`test-mysql-qualification`): native `EXPLAIN` before and after actual index creation, cost directionality, NULL-aware result set semantic checksums, ABBA live testing, and cleanup.
  - Live Planbench (`test-mysql-planbench-live`) and Live Index Replay (`test-mysql-liveix`).
  - Multi-version coverage tracking (5.7 / 8.0.x / 8.4.x).
- **Current Results**: All 7 sub-stages on 8.0.45 passed. Planbench yielded 44 PASS, 7 CHECK, 0 FAIL. Live Index Replay completed 18 cases with replay passing. Initialization, Smoke, and Matrix passed on 5.7.44 and 8.4.13, each with 1 whitelisted Shadow Skip.

### 3.4 PostgreSQL Offline Acceptance & Source Coverage Ledger
- **Detailed Report**: [reports/04-postgresql-offline.md](reports/04-postgresql-offline.md)
- **Test Scope**:
  - Layered Offline Suites: Static, EXPLAIN, Metadata, Dynamic, Advisor (49 `PG-IDX-*` rules), and HypoPG What-If public contract Golden tests.
  - Native Plan Fixture Replay: Replay of 112 PG `17.10` canonical cases (including 45 PG-specific syntax cases) and version-mismatch rejection verification.
  - SQL Diversity Suite: `make test-postgresql-diversity`.
  - Source Coverage Ledger Validation: `make test-postgresql-source-coverage` (verifies mapping completeness across all 483 MySQL scenarios, 51 canonical cases, and MySQL Go tests, tracking `covered`, `capability_gap`, and `out_of_scope`).

### 3.5 PostgreSQL Live Matrix & Strict HypoPG Gates (PG 16 & PG 17)
- **Detailed Report**: [reports/05-postgresql-live.md](reports/05-postgresql-live.md)
- **Prerequisites**: PG 16 and PG 17 must be executed separately on independent disposable instances, setting `SQL_GUNYU_POSTGRES_EXPECT_MAJOR=16|17` to prevent version mismatch.
- **Test Scope**:
  - Environment without HypoPG: `make test-postgresql-matrix` + `make test-postgresql-hypopg-missing` (verifies read-only catalog, native EXPLAIN, 45 PG syntax cases, graceful degradation without extension, and object cleanup).
  - Environment with HypoPG: `make test-postgresql-hypopg` + `make test-postgresql-source-coverage-live` (same-session visibility/isolation/cleanup, single vs. composite index attribution, candidate budget, partial failure with savepoint recovery, request timeout/cancellation/lock wait boundaries, and restricted role permission verification).
  - Live Semantic Equivalence Verification: `TestSQLDiversityNativeSemantics`, `TestNativeScenarioSemantics`, `TestRealStatsNativeSemantics`, `TestExistsOrderAndLimitNativeSemantics` (NULL-aware checksums).
  - Floating Patch Version Smoke (verifies no behavioral drift on latest patch releases).

### 3.6 Concurrency Race & Determinism Verification
- **Detailed Report**: [reports/06-race-determinism.md](reports/06-race-determinism.md)
- **Test Scope**:
  - Full Race Detection: `make test-race` (covering `pkg/mysql/...`, `pkg/postgresql/...`, `tests/mysql/{testkit,mysqlfixture,static,dynamic}`).
  - Shared State & Cache Isolation: Generic LRU, MySQL `table_cache` / `analysis_stats_cache` / `optimization_cache`, defensive copying, and in-flight concurrent reuse.
  - Output Determinism: Repeated executions with identical inputs produce byte-identical and semantically consistent outputs; shuffling relation, candidate, or statistics order does not change report ordering or fingerprints.

### 3.7 MySQL Endurance Soak Test
- **Detailed Report**: [reports/07-soak-mysql.md](reports/07-soak-mysql.md)
- **Prerequisites**: Run `tests/soak/mysql` (`//go:build soak`) on an independent disposable MySQL instance; strictly perform read-only analysis without executing input SQL.
- **Test Scope**:
  - Duration, concurrency, total analysis count, throughput, and quantile latencies.
  - Failure statistics and error categorization (required: 0 panics, 0 unexpected failures).
  - Resource stability: RSS / Heap / GC pause / Goroutine trends, confirming zero memory or connection leaks.
  - Canary Semantic & Signature Stability: Analysis output signatures for identical SQL remain consistent over extended runs.
- **Current Results**: 90-minute Soak test on MySQL 8.0.46 passed with status `PASS`.

### 3.8 SQL Analysis API Performance Benchmarks

The report first presents successful call latencies for MySQL `Analyze` post-warmup at 1 and 5 concurrency, followed by throughput, latency, and error profiles for the three public entrypoints during a 12-concurrency mixed benchmark. See [08-benchmark.md](reports/08-benchmark.md) for details.

### 3.9 Production Safety, Read-Only Boundary & Zero-Residue Audit
- **Detailed Report**: [reports/09-safety-cleanup.md](reports/09-safety-cleanup.md)
- **Test Scope**:
  - Read-Only Execution Boundary: Library core analysis path executes only metadata queries and `EXPLAIN` without `ANALYZE`; never executes caller-provided DML/DDL; never automatically applies recommended DDL.
  - Live Database Zero-Residue Audit: PostgreSQL `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1` (`TestPostgreSQLManagedObjectsAreFullyCleaned`) ensures zero leftover `sql_gunyu_*` schemas, temporary roles, or `idx_pg_*` indexes; MySQL confirms temporary indexes and test schemas are completely cleaned up post live-database runs.
  - Sensitive Data Sanitization: Verifies that logs, fixtures, and report artifacts contain no authentic DSNs, passwords, production database names, hostnames, or sample data rows.

### 3.10 Docker Demo End-to-End Smoke & Documentation Consistency
- **Detailed Report**: [reports/10-docker-demo-and-docs.md](reports/10-docker-demo-and-docs.md)
- **Test Scope**:
  - Docker Demo Unit Tests: `go test ./examples/docker_mysql/... -count=1`.
  - Image Build & Container End-to-End Smoke: `docker build -f examples/docker_mysql/Dockerfile -t sql-gunyu-demo:rerun-h1uxcy .` + `./examples/docker_mysql/smoke.sh sql-gunyu-demo:rerun-h1uxcy` (records startup time, idle memory, `/analyze` response in Chinese and English for preset SQLs, native plan, and index suggestion validation).
  - Documentation & External Contract Consistency: Alignment of `README.md` / `README.zh-CN.md`, `docs/api.md` / `docs/zh-CN/api.md`, `docs/openapi.yaml`, and `docs/rules/*.md` with verified behavior.
- **Current Results**: Demo unit tests, image build, MySQL 8.4.10 smoke, and public documentation verification passed on commit `41838e6` workspace. Ready in 24 seconds under a 512 MiB limit, idle memory at 213.1 MiB, container and anonymous volume cleanup passed.

---

## 4. Change Auditing, Transparent Skip Disclosures & Known Limitations

### 4.1 Golden / Fixture / Threshold Change Log

> Per [docs/testing.md](../../testing.md): Mechanically updating Golden files or relaxing thresholds to pass tests is strictly prohibited. Every change must record its trigger cause and human review conclusion.

| Changed File / Item | Change Type | Trigger Cause (Algorithm / Contract / Version) | Human Review Conclusion |
| --- | --- | --- | --- |
| `pkg/mysql/optimizer/testdata/global_cost_what_if_golden/*.golden.json` | Golden update | Updated 7 What-If Golden files relative to previous commit 7705cc3; this cycle verified against existing files | Golden replay passed; human sign-off for release change pending |
| `tests/postgresql/source_coverage/*.json` | Coverage ledger update | Synchronized 24 newly added MySQL unit test mappings and replaced deprecated entries (1997/1997 matched, 0 missing / 0 unknown) | `PASS` (reviewed) |
| Other thresholds / timeouts / tolerances | No changes this cycle | Executed using existing repository configurations | Rerun made no adjustments to thresholds, tolerances, or timeouts |
| 10 Docker Demo and documentation | Report backfill only | Recorded actual test and cross-check results | No changes to Golden files, fixtures, thresholds, skips, or timeouts |

### 4.2 Skip Audit Summary

> Requirement: Offline test skips must be **0**; live-database tests permit only whitelisted optional skips (e.g., explicit absence of DSN or uninstalled optional extensions), verified via `go test -json` in the respective sub-reports.

| Sub-report No. | Test Scope | Skip Count | Whitelisted? | Notes |
| --- | --- | --- | --- | --- |
| 01 | Offline Baseline Gate & Public Contract | `0` tests skipped | Yes | Strictly meets the 0-skip standard |
| 04 | PostgreSQL Offline Acceptance & Coverage Ledger | `0` tests skipped | Yes | All 10 sub-stages verified as 0-skip via `go test -json` |
| 02 | MySQL Offline Acceptance | `0` tests skipped | Yes | Verified across aggregated gates and individual stages |
| 06 | Concurrency Race & Determinism | `0` tests skipped | Yes | Full Race gate passed, 0 Data Races, 0 Skips |
| 03 | MySQL Live Database Suite | `8.0.45`: `0`; `5.7.44`/`8.4.13`: `1` each | Yes | `5.7.44`/`8.4.13` only skipped `TestShadowMySQLBackendWithRealInvisibleIndex` due to unconfigured Shadow DSN |
| 05 | PostgreSQL 16 / 17 Live Database Suite | `0` | Yes (0 Skips) | PG 16.14/16.16 and PG 17.10/17.12 had 0 failures, 0 skips across all stages |
| 10 | Demo Web Unit Tests, Contract & Version Tests | `0` | Yes | Verified via `go test -json`; the `COST` skip in Demo primary-key point lookup is a stage status within the report |

### 4.3 Unexecuted Test Items & Rationale

| Unexecuted Item | Reason Not Run | Risk Assessment & Mitigation |
| --- | --- | --- |
| Large-scale bulkload, long-running Fuzz, same-condition v0.3.1 performance comparison | Not covered in this test configuration | The independent performance window in 08 only covered the current MySQL workload; cross-version regression remains to be verified |
| 03 MySQL 5.7.44 / 8.4.13 Shadow, index qualification, live Planbench, and Live Index Replay | These two versions executed Init, Smoke, and Matrix; full suite was executed on 8.0.45 | Full suite conclusions apply to 8.0.45 in this cycle |
| 08 PostgreSQL comparable performance, API cold-start latency, single-entrypoint full capacity curve | This run tested pre-warmed MySQL Agent, covering 1- and 5-concurrency `Analyze` and 12-concurrency mixed load | Latency and throughput conclusions apply to tested operational conditions |
| 10 Other architectures, cacheless build, README live database execution, remote installation | Evaluated with linux/arm64 Demo image, local cache, and MySQL 8.4.10 sample database | README live database example was compiled only |

### 4.4 Known Limitations & Model Boundary Statements

- **Model Cost Semantics Statement**: MySQL internal costs and candidate plans serve relative benefit comparisons within the identical model and scope; they are **not** complete candidate plans of the native database optimizer, nor do they **imply** that real wall-clock execution time will decrease by the same proportion.
- **Unevaluable Boundary (`NOT_EVALUABLE`)**: Scenarios lacking statistics, containing unsupported syntax structures, or exceeding collection/search budgets explicitly degrade to `NOT_EVALUABLE` or produce descriptive advice only, emitting no executable DDL.
- **PostgreSQL Capability Boundary**: Current release relies on HypoPG native `EXPLAIN` comparison; the in-house PG cost model experiment remains on the `dev/pg_cost_model` branch. The source coverage ledger tracks 1,997 total entries: 1,011 covered, 333 `capability_gap`, 415 `out_of_scope`, and 238 `mysql_only`. See [04-postgresql-offline.md](reports/04-postgresql-offline.md) for details.

---

## 5. Final Release Sign-off Conclusion

| Verification Item | Conclusion |
| --- | --- |
| All release-blocking offline gates (01 / 02 / 04 / 06) passed with 0 Skips | `PASS` (01 / 02 / 04 / 06 all passed, 0 Skips) |
| Declared supported database versions live gates (03 / 05) passed | `PASS` (03 MySQL 5.7 / 8.0 / 8.4 and 05 PostgreSQL 16 / 17 passed within their respective test scopes) |
| Production read-only boundary and zero-residue audit (09) passed | `PASS` (7/7 audit items passed, 0 failures, 0 Skips) |
| MySQL 90-minute Soak test (07) | `PASS` |
| SQL Analysis API Performance Benchmark (08) | `PASS` (current release testing completed, 0 unexpected errors) |
| Docker Demo and public documentation consistency (10) passed | `PASS` (Demo, README examples, API/OpenAPI, and rule documents verified) |
| **Final Release Decision** | **`Go`** (All blocking and release-mandatory items passed) |
