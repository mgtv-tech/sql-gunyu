# Database Fixture Capture, Review, and Promotion Guide

This document provides reproducible procedures for capturing sanitized fixtures from disposable databases. It supplements `docs/testing.md` without lowering any database safety requirements specified therein.

## 1. Three Mandatory Separate Stages

1. **Capture**: Connect to an explicitly authorized disposable database to capture native EXPLAIN, metadata/statistics, and model inputs.
2. **Review**: Inspect versions, identities, sanitization, plans, row counts, index usage, cost direction, and un-evaluable states.
3. **Promote**: Place reviewed data into `tests/<dialect>/workloads/fixtures/<exact-version>/`, and subsequently replay in an environment without DSNs.

A successful capture does not imply that the fixture can be committed; likewise, a successful offline replay does not imply that real-database semantics, permissions, cleanup, or runtime performance have passed verification. Writing DSNs, passwords, hostnames, roles, temporary OIDs, sample rows, or production identifiers into fixtures is strictly prohibited.

## 2. General Pre-flight Checks

Run at the repository root:

```bash
git status --short
go test ./internal/testdbversion -count=1
make test-matrix-lint
```

Confirm that:

- The current checkout and target branch are correct, and existing uncommitted changes are recorded and will not be overwritten;
- DSNs exist only in shell environment variables or in external files with `0600` permissions outside the repository;
- The database/schema is explicitly disposable, and the test account cannot modify unrelated databases;
- The current run's DDL, ANALYZE, index creation, and drop operations have been explicitly authorized;
- Capture output is written first to `tests/*/workloads/results/` or an isolated worktree, and never directly overwrites reviewed fixtures.

## 3. MySQL Fixtures

### 3.1 Preparing the Test Database

```bash
export SQL_GUNYU_MYSQL_TEST_DSN='user:***@tcp(127.0.0.1:3306)/sql_gunyu_test_capture?charset=utf8mb4&parseTime=True&loc=Local'
make mysql-init
```

`make mysql-init` modifies database objects and must only be used on disposable schemas. Remote instances also require separate confirmation of network targets and DDL authorization.

### 3.2 Capturing to the Staging Directory

```bash
CAPTURE_DIR=tests/mysql/workloads/results/capture/mysql-$(date +%Y%m%d-%H%M%S)

SQL_GUNYU_CAPTURE_MYSQL_FIXTURES=1 \
make capture-mysql-fixtures MYSQL_CAPTURE_DIR="$CAPTURE_DIR"
```

For remote disposable MySQL instances, explicitly pass the following flag:

```bash
SQL_GUNYU_CAPTURE_MYSQL_FIXTURES=1 \
make capture-mysql-fixtures \
  MYSQL_CAPTURE_DIR="$CAPTURE_DIR" \
  MYSQL_CAPTURE_FLAGS=-allow-remote-ddl
```

Do not pass `-allow-remote-ddl` for shared, staging, or production databases. The capture entry point processes canonical DML with `-explain-only -allow-dml`: DML statements only enter EXPLAIN and never execute caller UPDATE/DELETE operations. The test harness will still create, analyze, and drop candidate indexes.

### 3.3 Verifying Versions and Integrity

```bash
find "$CAPTURE_DIR/fixtures" -name '*.json' | sort | wc -l
rg -n '"mysql_version"|"database_versions"|"model_revision"' "$CAPTURE_DIR/fixtures" | head -40
rg -n -i 'password|passwd|dsn|tcp\(|@tcp|hostname|sample_rows|page_samples' "$CAPTURE_DIR"
```

The canonical workload currently requires exactly one fixture per case. Inspect `report/environment.json` and the normalized exact version in the fixtures. The directory name must use the actual version (e.g., `mysql-8.0.45`) and must not be guessed based on the expected version.

### 3.4 Review and Promotion

```bash
VERSION=8.0.45  # Replace with the actual normalized version from the capture
DEST=tests/mysql/workloads/fixtures/mysql-$VERSION
test ! -e "$DEST"
mkdir -p "$DEST"
cp "$CAPTURE_DIR"/fixtures/*.json "$DEST"/

env -u SQL_GUNYU_MYSQL_TEST_DSN \
make test-mysql-fixtures MYSQL_FIXTURE_VERSION="$VERSION"
```

When updating an existing version, do not declare success after directly overwriting existing files. Generate them in an isolated worktree first, compare case by case: source version, SQL/candidate identity, metadata/statistics, before/after plans, output rows, index usage, direction differences, and model numbers before deciding whether to replace them.

## 4. PostgreSQL Fixtures

### 4.1 Current Capability Boundaries

Physical replay capture currently only supports the PostgreSQL 17 profile and is pinned to exact version 17.10. PostgreSQL 16 requires adding a separate profile, fixture path, and test entry point; PG17 files must not be copied or renamed to PG16.

### 4.2 PG17.10 Capture

Execute in a separate branch or worktree, because the current capture tests will update version-controlled inputs and goldens:

```bash
export SQL_GUNYU_POSTGRES_TEST_DSN='postgres://user:***@127.0.0.1:5432/sql_gunyu_test_capture?sslmode=disable'
export SQL_GUNYU_POSTGRES_EXPECT_MAJOR=17
export SQL_GUNYU_POSTGRES_EXPECT_VERSION=17.10

SQL_GUNYU_CAPTURE_POSTGRES_FIXTURES=1 \
make capture-postgresql-fixtures
```

For remote disposable PostgreSQL, the following must also be explicitly set:

```bash
export SQL_GUNYU_POSTGRES_ALLOW_REMOTE_DDL=1
```

This switch does not bypass checks for disposable database/schema or controlled object name prefixes.
Before performing any DDL, capture reads `server_version` and only proceeds if the normalized exact version matches `17.10`. Other minor versions of PG17 must also use separate fixture directories and expectations, and must not be written into `postgresql-17.10`.

### 4.3 Connected Re-verification, Offline Re-verification, and Diff Review

```bash
go test ./pkg/postgresql/cost \
  -run '^TestCanonicalPG17InternalProviderAgainstRealIndexes$' \
  -count=1 -v -timeout=10m

env -u SQL_GUNYU_POSTGRES_TEST_DSN \
make test-postgresql-fixtures POSTGRES_FIXTURE_VERSION=17.10

git diff -- \
  tests/postgresql/workloads/fixtures/postgresql-17.10/ \
  pkg/postgresql/cost/testdata/
```

Review 112 baselines, 53 candidates, planner settings, profile, model revision, cost/error/status, and plan diffs. Missing cases, leftover objects, version mismatches, or unexplained reverse samples must not be promoted.

## 5. Tiered Dynamic/Advisor/Cost/What-if Assets

Currently, MySQL planbench and PostgreSQL physical replay primarily cover plan and cost calibration. When adding tiered fixtures in the future, versioned inputs should be shared while keeping expectations separated:

```text
<dialect>-<exact-version>/dynamic/
├── manifest.json
├── mock_tables.json
├── native_plans/
└── expected/
    ├── dynamic/
    ├── advisor/
    ├── cost/
    └── what_if/
```

Dynamic asserts rules and query blocks; Advisor asserts index shapes, DDL, and safe degradation; Cost asserts operators, row counts, access paths, and direction; What-if asserts baseline/candidate status under the same provider/model/scope/unit. An update to one module must not mechanically rewrite expectations for other modules.

## 6. Prompts for Subagents / Other AIs

### 6.1 MySQL Capture Execution Prompt

```text
You are working in /Users/ken/git/sql-gunyu. First read root AGENTS.md, docs/testing.md, tests/mysql/README.md, and docs/developer_guide/fixture_capture_guide.md. Preserve dirty worktrees; do not reset, clean up, or commit credentials.

Goal: Capture new versioned replay fixtures on an explicitly authorized disposable MySQL schema. First verify the database name, server exact version, and whether it is a local address from SQL_GUNYU_MYSQL_TEST_DSN; do not print the DSN. Stop immediately if disposable status or remote DDL authorization is not confirmed.

Use make capture-mysql-fixtures, with output strictly directed to a brand new staging directory under tests/mysql/workloads/results/, never directly overwriting committed fixtures. After capture, verify case count, source.mysql_version, expected.database_versions, model revision, SQL/candidate identity, sanitized fields, and replay results. Do not mechanically accept changes in cost or index direction. Finally, report the actual commands, exact version, case count, failed cases, sensitive information scan results, cleanup results, and recommended target directory; do not promote or commit on your own.
```

### 6.2 Fixture Review and Promotion Prompt

```text
You are working in /Users/ken/git/sql-gunyu. Review only the staging fixtures I specify, without connecting to databases or reading DSNs. Read AGENTS.md, docs/testing.md, and docs/developer_guide/fixture_capture_guide.md.

Inspect canonical manifest identity, exact database version, profile, model revision, metadata/statistics, before/after plans, output rows, candidate indexes, index usage, and cost direction case by case. Scan for DSNs, passwords, hostnames, roles, temporary OIDs, sample rows, and production identifiers. Any missing items, duplicates, version mismatches, unexplained plan inversions, or sensitive information must FAIL; do not cover them up by modifying Golden files.

Only copy fixtures to the new <dialect>-<exact-version> directory after review passes, run the corresponding make test-*-fixtures, and run it once more in an environment without DSNs. List each case that experienced semantic changes along with reasons; do not commit.
```

### 6.3 PostgreSQL 16 Profile Implementation Prompt

```text
You are working in /Users/ken/git/sql-gunyu. First read AGENTS.md, docs/testing.md, tests/postgresql/README.md, and docs/developer_guide/fixture_capture_guide.md. Do not copy, rename, or relax version checks on PostgreSQL 17 fixtures to fake PostgreSQL 16 support.

Goal: Add a standalone physical replay profile and fixture capture/replay entry points for PostgreSQL 16. Start with code and offline tests only: abstract the current PG17 constants and paths into explicit profile registration while keeping PG17.10 behavior unchanged; add an explicit failure test when PG16 fixtures are missing; ensure each input matches exactly one exact version/profile. Do not connect to databases unless I explicitly authorize disposable PG16 in a follow-up message.

Upon completion, run focused tests, go test ./pkg/postgresql/cost -count=1, git diff --check, and report the steps and risks that still require real-database capture; do not update Golden files, and do not commit.
```

### 6.4 Tiered Dynamic Fixture Implementation Prompt

```text
You are working in /Users/ken/git/sql-gunyu. Read AGENTS.md, docs/testing.md, and docs/developer_guide/fixture_capture_guide.md. Preserve all existing changes.

Goal: Implement an offline fixture loader and test entry point for "shared versioned inputs with independent expectations for Dynamic/Advisor/Cost/What-if". First define minimal versioned schemas and validation for manifest, mock metadata, native plan identity, and the four expected modules; missing directories, duplicate cases, overlapping scopes, or version/profile/model mismatches must fail. Use small handwritten fixtures for unit tests; do not connect to databases, generate real fixtures, or modify existing Golden files.

Provide standalone go test/Make entry points for each module: Dynamic asserts rules and query blocks; Advisor asserts index shapes and safe degradation; Cost asserts plans/row counts/direction; What-if asserts provider/model/scope/unit and status. Finally, run focused tests, go test ./..., git diff --check, and list database versions that have not yet been captured; do not commit.
```
