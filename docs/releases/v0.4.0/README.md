# SQL GunYu v0.4.0 Release Notes

> Release Date: 2026-11-26<br>
> Module Path: `github.com/mgtv-tech/sql-gunyu`<br>
> Git Baseline: `v0.3.1` -> `v0.4.0` (Commit: `41838e6` / `7a473a2`)<br>
> Full Quality Report: [TEST_REPORT.md](TEST_REPORT.md) | [中文版本](../../zh-CN/releases/v0.4.0/README.md)

---

## 1. Overview & Major Milestones

`sql-gunyu` v0.4.0 is a major milestone release. This version establishes the **v2 unified public analysis contract**, introduces full **PostgreSQL 16/17 production support** powered by a session-isolated HypoPG what-if pipeline, delivers a completely refactored **MySQL whole-query cost optimizer & cost-driven index recommendation engine**, unifies generic **bounded LRU caching with singleflight request deduplication**, and provides a turn-key **Docker end-to-end demo** alongside comprehensive bilingual technical documentation.

### Key Highlights

- **Unified Analysis Contract (v2)**: Standardized `pkg/analysis.AnalysisReport` across MySQL and PostgreSQL dialects, 5-level numeric severity scale (`INFO=1` to `CRITICAL=5`), dynamic diagnostic policies, and evidence-preserving internationalization.
- **MySQL Whole-Query Cost Optimizer**: Phased agent lifecycle with lazy loading, comprehensive cost modeling for Top-N ordering, LIMIT, `SQL_CALC_FOUND_ROWS`, nested/multi-table `EXISTS` materialization, Semi-join Materialization, FirstMatch, and grouping.
- **Cost-Driven Index Recommendation**: Candidate index generation, pruning, and what-if comparison against native execution plans, including filter-first vs. order-first Top-N composite index competition.
- **PostgreSQL 16 & 17 Engine**: Production-ready pipeline with 193 rules, native HypoPG what-if evaluation with zero catalog residue, and a cross-dialect source coverage ledger tracking 1,997 test cases.
- **Generic Bounded LRU Cache**: Thread-safe bounded LRU caching with snapshot fingerprinting and singleflight concurrency deduplication, ensuring zero data races under high parallel load.
- **Turn-key Docker Demo & Soak Suite**: Containerized interactive demo with Web UI (`examples/docker_mysql`), 90-minute sustained MySQL Soak stress testing (`tests/soak/mysql`), and single-entry/mixed API benchmarks.
- **Repository Migration**: Official Go module path updated to `github.com/mgtv-tech/sql-gunyu`.

---

## 2. Breaking Changes & Migration Guide

### 2.1 Go Module Path Migration
The module import path has been migrated to the official repository:
- **Old**: `git.imgo.tv/ft/sql-gunyu`
- **New**: `github.com/mgtv-tech/sql-gunyu`

#### Action Required:
Update your `go.mod` file and all import statements:
```bash
go mod edit -replace git.imgo.tv/ft/sql-gunyu=github.com/mgtv-tech/sql-gunyu@v0.4.0
# Or update direct imports:
go get github.com/mgtv-tech/sql-gunyu@v0.4.0
```

### 2.2 Unified Analysis Report Contract (v2)
- Dialect-specific report structures have been deprecated in favor of `pkg/analysis.AnalysisReport`.
- All analysis results now serialize through the canonical v2 JSON schema defined in [docs/openapi.yaml](../../openapi.yaml).
- Public analysis APIs (`Analyze`, `AnalyzeStatic`) return `*analysis.AnalysisReport`.

### 2.3 5-Level Numeric Severity Scale
Diagnostic issue severity has migrated from arbitrary strings to a standardized 5-level numeric integer scale:
- `1`: `SeverityInfo`
- `2`: `SeverityNotice`
- `3`: `SeverityWarning`
- `4`: `SeverityError`
- `5`: `SeverityCritical`

Helper methods (`Severity.String()`, `ParseSeverity()`) remain available for display and filtering.

### 2.4 CGO Build Requirements by Dialect
- **MySQL Dialect**: Fully supports pure Go compilation (`CGO_ENABLED=0`).
- **PostgreSQL Dialect**: Requires CGO (`CGO_ENABLED=1`) with a C compiler (gcc/clang) due to native parser bindings (`libpg_query`).
- **Minimum Go Toolchain**: Go 1.22 or higher.

---

## 3. Detailed Features & Improvements

### 3.1 MySQL Engine & Cost Optimizer
- **Phased Agent Lifecycle**: Introduced lazy initialization; metadata and EXPLAIN collectors are invoked on demand. Static audits execute locally without initiating database connections.
- **Whole-Query Work & Cost Accounting**:
  - Accurate cost modeling for Top-N sort with `LIMIT`, including prefix-first vs. order-first index trade-off evaluation.
  - Support for `SQL_CALC_FOUND_ROWS` overhead accounting.
  - Deep modeling of nested and multi-table `EXISTS` subqueries, semi-join materialization, and `FirstMatch` strategies.
  - Cost calculations for streaming vs. temporary-table `GROUP BY` / aggregation.
- **Cost-Driven Index Recommendation**:
  - Automatically synthesizes candidate B-tree indexes based on predicate selectivity, join keys, and sort orders.
  - Evaluates candidate plans using simulated access paths and compares relative model cost reductions.
  - Transparently preserves evaluated candidate evidence (`evaluated_baseline_best`, `evaluated_improved`, `not_evaluable_*`) in the final report.
- **Sampling & Statistics**:
  - Distinct-value cardinality sampling for index prefixes without scanning full user datasets.
  - Frequency sampling for biased data distribution detection.
- **Broad Version Compatibility**: Verified across MySQL 5.7.44, 8.0.45, 8.0.46, 8.4.10, and 8.4.13, including legacy EXPLAIN decoding and version-aware metadata handling.

### 3.2 PostgreSQL 16 & 17 Engine
- **Native Dialect Pipeline**: Completely decoupled PostgreSQL pipeline (`pkg/postgresql/`) without cross-dialect dependencies on MySQL internals.
- **HypoPG What-If Evaluation**:
  - Session-isolated hypothetical index creation via HypoPG (`1.4.5+`).
  - Measures candidate benefits using native PostgreSQL `EXPLAIN` without touching disk or catalog.
  - Automatic error recovery for composite candidate failures.
  - Strict zero-residue enforcement: all hypothetical indexes are deterministically dropped upon session close.
- **193 Auditing Rules**:
  - Static AST rules, plan operator diagnostics, catalog maintenance freshness checks.
  - Critical DDL governance (locking behavior, table rewrites, replica identity).
  - Advanced index recommendations (JSONB GIN, Trigram, Partial, and Expression indexes).
- **Cross-Dialect Source Coverage Ledger**:
  - Synchronized test coverage ledger (`tests/postgresql/source_coverage/`) tracking 1,997 cases (1,011 covered, 333 capability gaps, 415 out of scope, 238 MySQL-only).

### 3.3 Caching, Determinism & Concurrency
- **Generic Bounded LRU Cache**: Memory-bounded, thread-safe LRU implementation (`internal/cache`) shared across dialect agents.
- **Snapshot Fingerprinting & In-Flight Deduplication**: Singleflight request deduplication prevents concurrent cache stampedes during simultaneous analysis requests.
- **Concurrency Safety**: Full test suite passes under Go race detector (`go test -race ./...`) with zero data races.
- **Deterministic Output**: Output results are independent of map iteration order, memory addresses, or run-time timestamps.

### 3.4 Production Safety & Security
- **Strict Read-Only Guarantee**: Analysis commands only execute read-only catalog queries and `EXPLAIN` (never `EXPLAIN ANALYZE`).
- **Zero Execution of User SQL**: Target SQL statements, recommendations, and DDLs are never executed on target databases.
- **Audit Logging & Residue Checks**: Verified via `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1` and comprehensive catalog audits to guarantee zero leftovers.

### 3.5 Delivery, Demos & Documentation
- **Docker MySQL Demo (`examples/docker_mysql`)**:
  - Interactive Web application demonstrating single-statement analysis, DDL review, and index suggestions.
  - Includes automated end-to-end smoke verification script (`smoke.sh`), passing within a 512MB RAM constraint on MySQL 8.4.10.
- **Comprehensive Bilingual Documentation**:
  - Architecture Whitepaper, API Reference, Testing Guide, and Security Specifications in both English (`docs/`) and Chinese (`docs/zh-CN/`).
  - Rule Reference Manuals: 66 MySQL rules and 193 PostgreSQL rules with good/bad SQL comparisons and mitigation guidance.
  - Full OpenAPI 3.0 specification (`docs/openapi.yaml`).

---

## 4. Supported Database Version Matrix

| Dialect | Officially Supported Range | Verified Versions | Test Modes |
|---|---|---|---|
| **MySQL** | 5.7+ | `5.7.44`, `8.0.45`, `8.0.46`, `8.4.10`, `8.4.13` | Offline Fixtures, Live DB Smoke, Matrix, 90-min Soak, Docker Demo |
| **PostgreSQL** | 16 & 17 | `16.14`, `16.16`, `17.10`, `17.12` | Offline Fixtures, Live DB Smoke, Matrix, HypoPG 1.4.5 What-If, Zero-Residue Audit |

---

## 5. Verification & Quality Gates Summary

All **10 release gates** established in the [Quality Specification](../../testing.md) passed with **0 offline skips**:

| Gate | Category | Scope | Status | Notes |
|---|---|---|---|---|
| **01** | Offline Baseline Gate & Public Contract | Offline / Mandatory | `PASS` | `make ci-fast`, contract tests, 0 Skips |
| **02** | MySQL Offline Acceptance | Offline / Mandatory | `PASS` | Cost & What-If regression suites, 0 Skips |
| **03** | MySQL Live Integration | Live DB / Opt-in | `PASS` | Verified on 5.7.44, 8.0.45, 8.4.13 |
| **04** | PostgreSQL Offline Acceptance | Offline / Mandatory | `PASS` | 10 sub-stages, coverage ledger, 0 Skips |
| **05** | PostgreSQL Live Matrix & HypoPG | Live DB / Opt-in | `PASS` | PG 16.14/16.16 & 17.10/17.12, 0 Skips |
| **06** | Race Concurrency & Determinism | Offline / Mandatory | `PASS` | `make test-race`, 0 Data Races |
| **07** | MySQL Endurance Soak Test | Live DB / Opt-in | `PASS` | 90-minute stress test on 8.0.46 |
| **08** | SQL Analysis API Performance | Public API / Load | `PASS` | 1-, 5-, and 12-concurrency load windows |
| **09** | Production Safety & Zero Residue | Comprehensive / Mandatory | `PASS` | Read-only path & zero-residue verified |
| **10** | Docker Demo & Doc Consistency | Deliverable / Mandatory | `PASS` | Demo smoke & OpenAPI/Doc checks passed |

Detailed logs and evidence can be found in the [Release Test Report](TEST_REPORT.md).

---

## 6. Known Limitations & Model Boundaries

1. **Model Cost Semantics**: MySQL internal cost estimations serve relative ranking of candidate plans within the same query scope. They do not represent native engine plan selections or guarantee an equivalent ratio of wall-clock latency improvement.
2. **PostgreSQL Standalone Cost Model**: PostgreSQL what-if analysis relies on native HypoPG execution; the experimental in-house cost model remains on the `dev/pg_cost_model` development branch.
3. **Parameterized SQL Boundary**: Unbound positional parameters (`$n` in PostgreSQL or `?` in MySQL without bound values) fall back to static AST analysis, as native EXPLAIN requires literal parameter bindings.

---

## 7. Contributors

Special thanks to all team members, reviewers, and contributors who contributed to this release!
