# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

[中文版本](CHANGELOG.zh-CN.md)

---

## [Unreleased]

### Added
- **Command-Line Interface (CLI)**: Added `cmd/sql-gunyu` supporting offline static SQL auditing (`lint`) and connected slow query analysis (`analyze`) for both MySQL and PostgreSQL.
- **Multi-Platform CLI Release Pipeline**: Automated GitHub Actions release workflow (`.github/workflows/cli-release.yml`) producing verified precompiled archives with SHA-256 checksums for Linux and macOS (`amd64` and `arm64`).
- **Batch Acceptance & Release Testing**: Added `tests/release/cli_smoke.sh` and opt-in live container acceptance `tests/release/cli_live.py`.

## [v0.4.0] - 2026-11-26

For comprehensive architecture details, benchmarks, and quality gate reports, see [v0.4.0 Release Notes](docs/releases/v0.4.0/README.md) and [v0.4.0 Test Report](docs/releases/v0.4.0/TEST_REPORT.md).

### Added
- **Public analysis contract (v2)**: MySQL and PostgreSQL `Analyze` and `AnalyzeStatic` return `*analysis.AnalyzeResult` (alias `*analysis.Report`).
- **Diagnostic severity**: Go's `Severity.Level()` ranges from 0 to 4. Public JSON uses the strings `INFO`, `NOTICE`, `WARNING`, `ERROR`, and `CRITICAL` in that order.
- **MySQL Whole-Query Cost Optimizer**:
  - Full query work and cost accounting covering Top-N ordering, LIMIT, and `SQL_CALC_FOUND_ROWS`.
  - Multi-table and nested `EXISTS` subquery materialization and `FirstMatch` semi-join modeling.
  - Streaming vs. temporary table `GROUP BY` and aggregation costing.
  - Phased agent lifecycle with lazy metadata/EXPLAIN loading.
- **Cost-Driven Index Recommendation**:
  - Synthesizes candidate B-tree indexes from predicates, join keys, and sort orders.
  - Compares filter-first and order-first Top-N composite indexes for `IN (...) ORDER BY ... LIMIT n`.
  - Full evidence retention for evaluated candidate plans (`evaluated_baseline_best`, `evaluated_improved`, etc.).
- **PostgreSQL 16 & 17 Support**:
  - Production-ready pipeline (`pkg/postgresql/`) with 193 rules.
  - Native HypoPG what-if evaluation pipeline with session isolation and strict zero-residue cleanup.
  - Cross-dialect source coverage ledger (`tests/postgresql/source_coverage/`) tracking 1,997 cases.
- **Caching & Concurrency Infrastructure**:
  - Generic bounded thread-safe LRU cache (`internal/cache`).
  - Snapshot fingerprinting and singleflight concurrent request deduplication.
  - Strict concurrency safety verified with 0 data races.
- **Delivery, Demos & Testing**:
  - Docker MySQL Demo application with interactive Web UI and automated smoke test (`examples/docker_mysql`).
  - 90-minute MySQL Soak endurance stress test suite (`tests/soak/mysql`).
  - Full OpenAPI 3.0 specification (`docs/openapi.yaml`).
  - Comprehensive bilingual documentation in English (`docs/`) and Simplified Chinese (`docs/zh-CN/`).

### Changed
- **Module Import Path**: Renamed official Go module path from `git.imgo.tv/ft/sql-gunyu` to `github.com/mgtv-tech/sql-gunyu`.
- **Minimum Go Version**: Requires Go 1.22+.
- **Build Requirements**: MySQL dialect supports pure Go (`CGO_ENABLED=0`); PostgreSQL dialect requires CGO (`CGO_ENABLED=1`) for `libpg_query`.

### Fixed
- Fixed missing explain information and relation binding across subqueries and virtual tables.
- Fixed correlated scalar subquery evaluation and covering index projection.
- Fixed legacy EXPLAIN decoding on MySQL 5.7 and version-aware metadata collection.
- Fixed partial candidate index failure handling in HypoPG what-if pipeline.

### Security
- Enforced strict read-only boundary across all database operations (`EXPLAIN` without `ANALYZE`).
- Target SQL and recommended DDLs are never executed on target databases.
- Added automated residue audit verification (`SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1`).

---

## [v0.3.1] - 2026-10-12

### Fixed
- Fixed missing EXPLAIN information during query analysis.

---

## [v0.3.0] - 2026-09-28

### Added
- PostgreSQL `MessageRef` and offline multilingual re-render capabilities.
- MySQL diagnostic coordinator and built-in rulesets.
- Structured relation references and multi-database agent support.
