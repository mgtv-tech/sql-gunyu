# Contributing Guide

Thank you for contributing to `sql-gunyu`. We welcome contributions covering bug fixes, tests, documentation, rules, database adaptations, cost models, and engineering quality improvements.

SQL auditing and optimization advice can affect query results, write scopes, and locking behaviors on production databases. Therefore, all contributions must prioritize SQL semantic correctness and provide testing evidence commensurate with the risk level.

For complete testing specifications, see `docs/testing.md`. This document outlines the contribution workflow and pull request merge requirements.

## Before You Begin

Before getting started, please read:

- `README.md` or `README.zh-CN.md`;
- `docs/testing.md`;
- `AGENTS.md` in the repository root and target subdirectories;
- The corresponding rule, design, and testing documents for MySQL or PostgreSQL.

Your development environment requires at least:

- Go 1.22 or a compatible toolchain;
- Git;
- CGO environment (gcc/clang) required by the PostgreSQL parser (`libpg_query`);
- A disposable MySQL or PostgreSQL instance only when running opt-in integration tests.

Standard unit tests and offline regressions must run successfully in an environment without databases, network access, or DSNs.

## Identifying the Owning Layer

Before making changes, determine which layer owns the problem:

- **parser / binder**: Syntax, AST, field positions, aliases, query blocks, and name resolution;
- **EXPLAIN**: Native plan parsing, nodes, fields, and condition mappings;
- **metadata / db**: Schema, indexes, statistics, sampling, permissions, and caches;
- **optimizer / rules**: Diagnostics, suggestions, Issue fields, deduplication, and sorting;
- **cost / what-if**: Selectivity, access paths, physical operators, candidate designs, and whole-query comparison;
- **analysis / API**: Cross-database public analysis contract, serialization, and error contracts;
- **locale / docs**: Messages, translations, rule statuses, and documented public behaviors.

Fix problems in their owning layer. Do not introduce high-level SQL string checks to bypass defects in the parser, metadata, or cost model layers.

## Basic Contribution Workflow

1. Inspect the existing behavior of the workspace and target codebase.
2. For defect fixes, add a regression test that fails against the old implementation first; for new capabilities, define acceptance test cases beforehand.
3. Make the smallest verifiable implementation change.
4. Run tests for the affected package(s).
5. Run `make ci-fast` before committing; run `make ci` when preparing a pull request.
6. Complement with real-database smoke tests, matrix tests, or benchmarks depending on the scope of impact.
7. Update related documentation and localization resources.
8. Detail verification results, unexecuted tests, and remaining risks in the PR description.

Avoid mixing unrelated refactorings, bulk formatting, dependency upgrades, or Golden file rewrites into a single PR. Larger architectural changes should reach consensus first via an issue, discussion, or standalone design document.

## Verification Entry Points

- **During development**: Run `go test` on affected packages for the fastest feedback loop.
- **Before standard commits**: Run `make ci-fast`, which covers `go vet`, all offline tests, external fixture replay, and diff checks.
- **Preparing a PR**: Run `make ci`, which adds race detection (`-race`) on top of `ci-fast`.
- **Modifying database connections, catalog/metadata, native EXPLAIN, providers, or initialization/cleanup logic**: Run corresponding smoke tests on a safe, disposable database.
- **Modifying version compatibility, plan calibration, real indexes, or bulk-loading behaviors**: Add matrix or benchmark suites according to impact; these suites are opt-in and not part of default CI.

## Testing Responsibilities

All behavioral changes require adding or adjusting tests. The verification scope must match the risk level of the modification, with `docs/testing.md` serving as the authoritative specification.

Typical minimum requirements:

- **Bug fixes**: Regression test cases, adjacent counter-examples, and related boundary conditions;
- **New rules**: Positive cases, negative cases, boundaries, stable Issue fields, and localization tests;
- **parser / binder**: Structure, positions, scopes, and explicit behavior for unsupported syntax;
- **EXPLAIN**: Supported database versions, missing fields, unknown node fallback, and degradation;
- **metadata / cache**: Permissions, missing statistics, cache invalidation, copy isolation, and concurrency;
- **Index suggestions**: Executability, existing index reuse, column ordering, covering indexes, data types, and unsafe fallback;
- **cost / what-if**: Baseline vs. candidate comparisons, output row counts, access paths, index utilization, and cost direction;
- **Public API**: Compilation, JSON serialization, stable ordering, `omitempty`, and error contracts;
- **Hot paths**: Benchmarks or equivalent performance evidence.

Tests should assert against stable semantic fields rather than fragile full-sentence description strings.

## SQL Semantics and Recommendation Safety

Rules, rewrites, and index suggestions must account for:

- `NULL` semantics and three-valued logic;
- Implicit type conversion, character sets, collation, and operator classes;
- INNER / LEFT / RIGHT / FULL JOIN preserved-row semantics and predicate pushdown boundaries;
- Subquery correlation, scalar constraints, and behavioral differences among `IN`, `NOT IN`, and `EXISTS`;
- `DISTINCT`, aggregation, window functions, and set operations;
- `ORDER BY`, `LIMIT`, `OFFSET`, and nondeterminism when explicit ordering is omitted;
- Target relations, `WHERE` scope, multi-source matching, and locking behavior for `UPDATE` / `DELETE` / `MERGE`;
- Identifier quoting, index columns, data types, and length constraints.

If semantic safety cannot be proven, do not emit executable SQL. Return a qualified explanation, lower confidence, or report an un-evaluable status.

## Golden Files and Fixtures

Golden files and fixtures serve as regression baselines, not substitutes for algorithm correctness.

When modifying them:

- Verify first that discrepancies stem from intended algorithmic, contract, or database-version changes;
- Generate fixtures using the fixed, reproducible workflows provided by the repository;
- Inspect the complete semantic diff rather than merely making tests pass;
- Document the generation command, source version, and key changes in the PR;
- Avoid bundling fixture updates with unrelated functional modifications;
- Ensure that no real DSNs, passwords, hostnames, roles, production identifiers, or raw data rows are included.

Mechanically batch-updating Golden files, loosening thresholds, or deleting failing cases is strictly prohibited.

## Real-Database Testing

Real-database tests are opt-in by default and may connect only to a dedicated, disposable database or schema.

Before running them, ensure:

- The correct MySQL/PostgreSQL environment variables are configured;
- The server major version matches the test target;
- Whether the test creates or drops tables, schemas, indexes, or extension objects;
- Cleanup logic (`t.Cleanup`) and leftover-object audits are thorough;
- No DSNs, hostnames, or credentials are leaked into test output or logs.

The library's normal analysis path must never execute caller-provided DML, DDL, or recommended SQL. Real index creation or result validation may only be executed by isolated test harnesses on explicitly authorized test databases.

Omitting real-database tests is permitted, but the PR must explain why and specify which CI, nightly, or maintainer workflow will cover validation.

## Concurrency and Performance

When modifying shared caches, catalogs, statistics, sampling, or global optimization routines, run race detector tests (`-race`) and verify that shared objects are not mutated in place.

When touching hot paths, evaluate:

- Algorithmic time and space complexity;
- AST walk and parse counts;
- Database round trips;
- Metadata, statistics, and sampling requests;
- Cache hits, misses, and invalidation costs;
- Memory allocations and large object copies;
- Concurrent lock contention.

If significant performance impact is possible, provide benchmark, performance test, or profiling comparisons from the same test environment.

## Documentation and Localization

The following changes require synchronized documentation updates:

- Public APIs, configuration options, supported versions, or public behaviors;
- Rule implementation status, severity, or recommendation content;
- Cost semantics, comparison scopes, providers, units, or thresholds;
- Canonical workloads, fixtures, benchmarks, or integration test workflows.

When adding or modifying diagnostic messages, keep default English messages in Go `i18n.Message` values and update Chinese translations in the matching locale files, verifying both the default language and request-level language overrides.

## AI-Assisted Contributions

AI programming tools are permitted, but AI-generated code is held to the same engineering and quality standards as human-authored code.

Contributors must:

- Understand and be able to explain the submitted implementation and tests;
- Verify that the AI did not bypass the appropriate architectural layer;
- Check SQL semantics, database safety, concurrency, and performance risks;
- Independently verify that tests actually executed and were not skipped due to build tags, missing environments, or conditional skips;
- Take full responsibility for the final code, tests, documentation, and database operations.

Do not substitute reproducible test evidence with claims such as "AI suggested" or "tested by AI".

## Submitting a Pull Request

The PR description should include:

- Problem statement and objective;
- Owning layer and summary of behavioral changes;
- Analysis of SQL semantics, compatibility, concurrency, and performance risks;
- Added or modified test cases;
- Executed commands and verification results;
- Omitted real-database, version, performance, or race tests, along with the rationale;
- Whether Golden files, fixtures, thresholds, skips, or timeouts changed;
- Whether documentation and localization were updated;
- Known limitations and follow-up work.

Reviewers may request splitting unrelated changes, providing counter-examples or real-database evidence, restoring weakened assertions, or moving major architectural changes to an independent discussion.

## Merge Requirements

In general, a PR must satisfy:

- A clear scope of changes situated in the correct architectural layer;
- SQL semantic correctness and database safety risks explicitly documented;
- Necessary tests added and passing;
- Required CI checks passing;
- Golden files, fixtures, and threshold changes manually reviewed;
- Public documentation, rule statuses, and translations synchronized;
- No local test artifacts, coverage outputs, logs, database dumps, or credentials committed.

Passing CI does not guarantee that a change is correct; maintainers review implementations, test efficacy, and database evidence in combination.
