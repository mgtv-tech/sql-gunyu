# 05 - PostgreSQL Live Matrix & HypoPG Strict Gate Test Report (PG 16 & PG 17)

> Return to main report: [TEST_REPORT.md](../TEST_REPORT.md)

## Basic Information

| Field | Content |
| --- | --- |
| Current Status | `PASS` |
| Execution Time | 2026-11-26 17:34–17:36 PST |
| Git Commit | `41838e6` (including tested workspace changes) |
| PG 16 Exact Version & HypoPG Version | Pinned image `16.14 (Debian 16.14-1.pgdg12+1)` + HypoPG `1.4.5` (`1.4.5-1.pgdg12+1`); Floating patch `16.16 (Debian 16.16-1.pgdg12+1)` |
| PG 17 Exact Version & HypoPG Version | Pinned image `17.10 (Debian 17.10-1.pgdg12+1)` + HypoPG `1.4.5` (`1.4.5-1.pgdg12+1`); Floating patch `17.12 (Debian 17.12-1.pgdg12+1)` |
| Target Environment Type | Local Docker (`24.0.2`, `darwin/arm64`, Go `go1.25.10`) independent disposable containers, bound only to `127.0.0.1` random ports, all destroyed post-test |

## Prerequisites & Authorization Confirmation

> **Mandatory Requirements**:
> - [x] Explicit user authorization has been obtained;
> - [x] PG 16 and PG 17 are executed separately on independent disposable instances, with `SQL_GUNYU_POSTGRES_EXPECT_MAJOR=16|17` explicitly set;
> - [x] Both stages (without HypoPG installed and with HypoPG installed) verified independently;
> - [x] Reports and logs contain no authentic DSNs or credentials (all containers destroyed via `docker rm -f`).

## Test Objectives & Acceptance Criteria

- **Stage Without HypoPG** (executed separately for PG 16 & PG 17):
  - `make test-postgresql-matrix` (read-only catalog, native EXPLAIN, 45 PG syntax cases, SQL diversity live semantics, zero-residue audit) all pass.
  - `make test-postgresql-hypopg-missing` (graceful degradation when extension is absent) passes with **0 Skips**.
- **Stage With HypoPG Enabled** (executed separately for PG 16 & PG 17):
  - `make test-postgresql-source-coverage-live` (including `make test-postgresql-hypopg`, 5 live semantics and cleanup failure tests, 3 connection pipeline tests, 1 managed object zero-residue audit) all pass with **0 Skips** (`run_required_postgresql_tests` strictly rejects subtest skips).
  - Verifies same-session isolation, single vs. composite index attribution, candidate budgets, partial failure with savepoint recovery, request timeout/cancellation/lock wait boundaries, and restricted role permission boundaries.
- **Floating Patch Smoke**: Confirms latest `postgres:16-bookworm` / `postgres:17-bookworm` patches introduce no breaking drift.

## Standard Execution Commands

```bash
# Execute separately on PG 16 (16.14) and PG 17 (17.10) pinned image containers:
export SQL_GUNYU_POSTGRES_TEST_DSN='host=127.0.0.1 port=<ephemeral> user=postgres dbname=postgres sslmode=disable'
export SQL_GUNYU_POSTGRES_EXPECT_MAJOR=16 # or 17

# Stage A: When hypopg extension is not installed
make test-postgresql-matrix
make test-postgresql-hypopg-missing

# Install matching pinned hypopg extension:
# apt-mark hold postgresql-$MAJOR && apt-get install -y --no-install-recommends postgresql-$MAJOR-hypopg=1.4.5-1.pgdg12+1
# psql -U postgres -d postgres -c 'CREATE EXTENSION IF NOT EXISTS hypopg;'

# Stage B: When hypopg extension is installed (automatically enables SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1)
make test-postgresql-source-coverage-live

# Stage C: Floating patch images (postgres:16-bookworm -> 16.16, postgres:17-bookworm -> 17.12)
make test-postgresql-smoke
```

## Execution Results Summary

### PostgreSQL 16

| Stage / Suite | Command | Status | Mandatory / Actual Passed / Skip | Duration | Notes |
| --- | --- | --- | --- | --- | --- |
| Connection Matrix (No HypoPG, `16.14`) | `make test-postgresql-matrix` | `PASS` | 6 top + 122 subtests / All passed / `0` Skip | `8.25s` | Includes 45 PG syntax cases, SQL diversity, and zero-residue audit |
| Missing HypoPG Fallback (`16.14`) | `make test-postgresql-hypopg-missing` | `PASS` | 1 top + 2 subtests / All passed / `0` Skip | `1.32s` | Both `required` & `preferred` passed |
| HypoPG Strict Gate + Live Coverage & Zero Residue (`16.14` + HypoPG `1.4.5`) | `make test-postgresql-source-coverage-live` (incl. `test-postgresql-hypopg`) | `PASS` | 16 top + 314 subtests / All passed / `0` Skip | `21.14s` | Incl. 7 HypoPG + 5 live semantics/cleanup + 3 connection pipelines + 1 zero-residue |
| Floating Patch Smoke (`16.16`) | `make test-postgresql-smoke` | `PASS` | 2 top + 0 subtests / All passed / `0` Skip | `1.24s` | Read-only catalog and native EXPLAIN Smoke passed |

### PostgreSQL 17

| Stage / Suite | Command | Status | Mandatory / Actual Passed / Skip | Duration | Notes |
| --- | --- | --- | --- | --- | --- |
| Connection Matrix (No HypoPG, `17.10`) | `make test-postgresql-matrix` | `PASS` | 6 top + 122 subtests / All passed / `0` Skip | `4.64s` | Includes 45 PG syntax cases, SQL diversity, and zero-residue audit |
| Missing HypoPG Fallback (`17.10`) | `make test-postgresql-hypopg-missing` | `PASS` | 1 top + 2 subtests / All passed / `0` Skip | `1.35s` | Both `required` & `preferred` passed |
| HypoPG Strict Gate + Live Coverage & Zero Residue (`17.10` + HypoPG `1.4.5`) | `make test-postgresql-source-coverage-live` (incl. `test-postgresql-hypopg`) | `PASS` | 16 top + 314 subtests / All passed / `0` Skip | `18.61s` | Incl. 7 HypoPG + 5 live semantics/cleanup + 3 connection pipelines + 1 zero-residue |
| Floating Patch Smoke (`17.12`) | `make test-postgresql-smoke` | `PASS` | 2 top + 0 subtests / All passed / `0` Skip | `0.96s` | Read-only catalog and native EXPLAIN Smoke passed |

## Detailed Evidence & Anomaly Analysis

- **PG16 vs PG17 Behavioral Differences**:
  - Pinned images `16.14` / `17.10` both passed matrix, fallback, HypoPG strict gate, and live semantic tests. Floating images `16.16` / `17.12` both passed read-only catalog and native EXPLAIN Smoke. Executed suites had 0 failures and 0 Skips throughout.
- **Restricted Role Permissions & Lock Wait Timeout Boundaries**:
  - `TestAgentHypoPGRequestBoundaries`, `TestAgentHypoPGRequiredOnRealServer`, `TestAgentHypoPGComplexIndexCandidates`, `TestAgentHypoPGPredicateAttribution`, `TestAgentHypoPGIndexCandidateAttribution`, and `TestAgentHypoPGIndexAlternativesAndBudget` all passed on PG 16.14 and PG 17.10 (0 Skips).
- **Zero-Residue Audit Results (`SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1`)**:
  - `TestPostgreSQLManagedObjectsAreFullyCleaned` passed on both PG 16.14 and PG 17.10 at the completion of Stage A (No HypoPG) and Stage B (With HypoPG), verifying zero leftover `sql_gunyu_*` schemas, temporary roles, or `idx_pg_*` indexes.
  - All 6 temporary Docker containers (including twice-recreated pinned version instances) were destroyed post-test; `docker ps` confirmed zero residual test containers.
- **CI Environment Dependency Notice (Not a product defect)**:
  - During initial setup, the repository release metadata timestamp was ahead of container clock, causing APT to reject updates. After recreating instances and running `apt-get -o Acquire::Max-FutureTime=172800 update`, signature validation was preserved and `1.4.5-1.pgdg12+1` was pinned and installed; both versions completed validation.

```text
PG16 (16.14 + HypoPG 1.4.5):
  matrix: 6 top / 122 subtests PASS, 0 skip (8.25s)
  hypopg-missing: 1 top / 2 subtests PASS, 0 skip (1.32s)
  source-coverage-live: 16 top / 314 subtests PASS, 0 skip (21.14s)
  floating smoke (16.16): 2 top PASS, 0 skip (1.24s)

PG17 (17.10 + HypoPG 1.4.5):
  matrix: 6 top / 122 subtests PASS, 0 skip (4.64s)
  hypopg-missing: 1 top / 2 subtests PASS, 0 skip (1.35s)
  source-coverage-live: 16 top / 314 subtests PASS, 0 skip (18.61s)
  floating smoke (17.12): 2 top PASS, 0 skip (0.96s)
```

## Conclusion & Backfill Summary

- **Section Conclusion**: `PASS`
- **Highlights Synchronized to Main Report**:
  - PG 16 (`16.14` pinned + `16.16` floating) and PG 17 (`17.10` pinned + `17.12` floating) passed all live matrices, graceful fallback without HypoPG, HypoPG `1.4.5` strict gate, live semantic checksums, and zero-residue audits, with **0 failures and 0 Skips** throughout.
  - Note the package versions and APT release metadata timestamp drift in CI pinned images (see above).
