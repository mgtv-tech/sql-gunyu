# AGENTS.md

This document applies to the entire `sql-gunyu` repository. It constrains how automated coding agents and AI programming tools should work.

This is not the complete testing specification. Before starting work, read the applicable `AGENTS.md` files in the current directory and parent directories. Read other documents according to the task scope:

- For contribution workflow, pull requests, or merge requirements, read `CONTRIBUTING.md`.
- When changing code, tests, or public behavior, first identify the layer being changed, then read the matching sections in `docs/testing.md`.
- For cross-layer capabilities, the public analysis contract, test infrastructure, CI, Golden files, fixtures, real databases, the cost model, shared caches, concurrency, or performance, read `docs/testing.md` in full.
- Pure documentation errata, comment-only edits, or local refactors that do not change behavior do not require reading those documents in full.

Use the following mapping to locate the relevant sections of `docs/testing.md`:

| Change scope | Focus sections |
|---|---|
| Public API or result model | Tests for the changed layer; regression tests |
| Parser or Binder | Parser and Binder; SQL semantic validation |
| Rules or diagnostics | Rules and diagnostics; SQL semantic validation |
| Index or SQL suggestions | Index and SQL suggestions; SQL semantic validation |
| EXPLAIN, Metadata, or Statistics | EXPLAIN, Metadata, and Statistics |
| Cost or What-if | Cost and What-if; determinism and concurrency; performance and scale |
| Golden or Fixture | Golden and Fixture |
| CI or real databases | Real-database safety; CI layering; Skip, failures, and thresholds |

If a local `AGENTS.md` conflicts with this document, the more specific file wins. Explicit user requirements for the current task take precedence over both.

## Project scope

`sql-gunyu` is a Go framework for SQL auditing and optimization advice. It currently supports MySQL and PostgreSQL. Core capabilities include:

- SQL parsing, AST transformation, name binding, and static rule auditing
- Native EXPLAIN parsing for MySQL and PostgreSQL
- Collection of schema, index, statistics, and controlled sample data
- Cost estimation for access paths, JOIN, subqueries, sorting, aggregation, CTEs, window functions, and DML
- Index suggestions, SQL rewrite suggestions, and whole-query what-if comparison
- Stable diagnostics, a public analysis contract, and multilingual messages

Optimization advice must preserve SQL semantics first. No performance improvement may change the result set, `NULL` semantics, duplicate rows, ordering, aggregation results, locking behavior, or DML impact scope.

Internal costs and candidate plans exist to compare relative benefit inside a consistent model. They are not native database candidate plans, and they are not actual runtime. Do not describe a model cost reduction as proof that the database will choose that plan, or that wall-clock time will drop by the same ratio.

## Repository layout

- `pkg/analysis/`: cross-database public analysis contract
- `pkg/mysql/`: MySQL Agent, Parser, EXPLAIN, metadata, rules, and cost model
- `pkg/postgresql/`: PostgreSQL Agent, Parser, Binder, EXPLAIN, metadata, rules, cost model, and HypoPG provider
- `pkg/i18n/`, `locales/`: shared and dialect localization resources
- `tests/mysql/`: MySQL real-database tests, canonical workload, fixtures, and planbench
- `tests/postgresql/`: PostgreSQL real-database tests, canonical workload, fixtures, and bulk loader
- `internal/postgresqltestenv/`, `internal/postgresqltestworkload/`: PostgreSQL test-environment safety checks and shared workload contracts
- `docs/mysql/mysql_sql_rules.md`, `docs/postgresql/postgresql_sql_rules.md`: dialect rule status
- `docs/rules/mysql_rules.md`, `docs/rules/postgresql_rules.md`: dialect rule reference manuals
- `docs/testing.md`: complete testing specification

Primary analysis flow:

```text
Agent -> Parser/Binder -> EXPLAIN -> Metadata/Statistics
      -> Optimizer rules -> Cost/what-if -> Issues/Suggestions
```

Before changing code, identify which layer owns the problem. Do not add SQL-string special cases in the optimizer to hide root causes in the parser, binder, metadata, EXPLAIN, or cost model.

## Workflow

1. Run `git status --short` and preserve any existing user changes.
2. Read the applicable `AGENTS.md`, then read the contribution and testing documents required by the rules above.
3. Identify the owning layer. Check existing public APIs, rule names, JSON fields, thresholds, and compatibility range.
4. For defects, add a regression test that reproduces the root cause first. For new capabilities, cover at least positive cases, negative cases, and boundaries.
5. Make the smallest verifiable change. Do not opportunistically refactor or reformat unrelated files.
6. Start with the narrowest tests, then widen the verification scope.
7. Check impact on semantics, performance, concurrency, determinism, compatibility, and database safety.
8. In the final report, include the changes, verification, tests that were not run, and remaining risks.

Do not change public APIs, JSON contracts, rule names, Issue types, default thresholds, or supported versions unless the task explicitly requires it.

## Layer boundaries

- SQL syntax, AST, field positions, and query-block issues belong in the parser/binder.
- Native plan fields, nodes, and condition mapping belong in the EXPLAIN layer.
- Schema, indexes, statistics, sampling, permissions, and cache issues belong in the db/metadata layer.
- Selectivity, access paths, physical operators, and candidate plans belong in the cost layer.
- The optimizer uses existing evidence to produce diagnostics, suggestions, deduplication, and stable output.
- Public fields and cross-database serialization belong in `pkg/analysis/` or the corresponding public result model.

Static AST rules may report only facts proven by the SQL text. Conclusions that depend on indexes, data volume, selectivity, statistics, or the execution plan must use metadata or EXPLAIN evidence.

## SQL semantic requirements

When adding or changing rules, rewrites, index suggestions, or the cost model, check at least:

- statement type and target database version
- schema, table, alias, and query-block ownership
- `NULL`, three-valued logic, implicit type conversion, character set, and collation
- INNER/LEFT/RIGHT/FULL JOIN preserved-row semantics and predicate pushdown boundaries
- subquery correlation, scalar constraints, and differences among `IN`, `NOT IN`, and `EXISTS`
- `DISTINCT`, `GROUP BY`, `HAVING`, window functions, and set operations
- `ORDER BY`, `LIMIT`, OFFSET, and nondeterminism when no explicit order is present
- target relations, WHERE scope, multi-source matching, and locking behavior for UPDATE/DELETE/MERGE
- whether suggested SQL is executable, and whether identifier quoting and index columns are valid

If semantic safety cannot be proven, do not emit executable rewrites or DDL. Return a qualified explanation, lower the confidence, or state why the case cannot be evaluated.

Persistent index design must not be determined by the literal predicate values of the current SQL. Those values may only estimate expected benefit for that SQL instance; they must not change the default index shape.

## Testing requirements

`docs/testing.md` is authoritative. Minimum requirements include:

- Defect fixes must have a regression test that covers the root cause.
- New rules must cover positive cases, negative cases, boundaries, stable semantic fields, and applicable languages.
- Parser changes must verify AST structure, positions, aliases, and query blocks.
- EXPLAIN changes must verify supported versions, missing fields, and unknown-node fallback.
- Metadata/cache changes must verify permissions, invalidation, copy/sharing, and concurrency.
- Cost/what-if changes must verify both baseline and candidate, output row counts, access paths, index use, and cost direction.
- Changes to shared caches, catalogs, sampling, or global optimization must run race tests.
- Hot-path changes, or changes that may substantially increase database requests, must provide benchmark, performance-test, or profiling evidence.

Ordinary unit tests must run offline by default. They must not depend on the network, a real database, or local environment variables.

## Do not weaken tests

Do not make CI pass by:

- mechanically updating Golden files or fixtures
- deleting positive cases, negative cases, boundaries, or semantic assertions
- turning failures into logs, `CHECK`, warnings, or unconditional skips
- loosening cost-error, coverage, performance, timeout, or other thresholds
- asserting only that a result is non-empty instead of checking stable semantic fields
- mocking core behavior that a real database should verify
- generating results from the current time, unseeded randomness, or map iteration order

If Golden files, thresholds, skips, or timeouts must change, prove that the cause is an intended algorithm, database-version, or test-environment change, and call it out separately in the delivery report.

## Database safety

- The library's normal analysis path may only parse SQL, read metadata/statistics, and run EXPLAIN without `ANALYZE`.
- Do not execute caller-provided DML, DDL, or recommended SQL.
- Do not write real DSNs, passwords, production database names, hostnames, roles, or sample rows into code, logs, docs, or fixtures.
- Do not run initialization, benchmark, fixture-generation, or cleanup commands that create, drop, or modify database objects unless the user explicitly authorizes it.
- Real-database tests must use an explicit disposable database/schema.
- Tables, schemas, indexes, and extension state created by tests must be restored with `t.Cleanup` or an equivalent mechanism.
- Cleanup failure must fail the test, and an independent leftover-object audit should run when possible.
- Integration tests should skip explicitly when the corresponding DSN is missing. Do not fall back to hardcoded credentials.

## Go, concurrency, and performance

- Stay compatible with Go 1.22.
- Run `gofmt` after changing Go files.
- Exported identifiers must have accurate Go docs.
- Use `%w` to preserve error causes, and add context for the operation, table, rule, or plan stage.
- Long database operations must use the caller-provided `context.Context`.
- Treat shared caches, statistics, index slices, and plan objects as concurrently readable. Do not mutate them in place.
- What-if analysis should copy shared data before modifying it.
- Avoid repeated AST walks, repeated parsing, repeated metadata requests, unconditional sampling, and large-object copies.
- Output must not depend on the current time, random sampling order, or map iteration order.

## Documentation and localization

- Update the README and API docs when public APIs, configuration, supported versions, or behavior change.
- Update the matching dialect rule docs when rule status, severity, or behavior changes.
- Update related design and testing docs when cost semantics, comparison scope, thresholds, or benchmarks change.
- Keep default English messages in Go `i18n.Message` values, and put Chinese translations in the corresponding locale files.
- Rule-message changes should test default English, Chinese, and request-level language override.

## Verification commands

Run from the narrowest scope to the widest:

```bash
gofmt -w <changed-go-files>
go test ./path/to/changed/package -count=1
go test ./... -count=1
go vet ./...
git diff --check
```

When shared state, caches, catalogs, sampling, or global optimization are affected, also run:

```bash
go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1
```

After changing code, AI agents do not need to run `make ci-fast` or the full test suite by default. Run narrow verification for the changed scope, such as `gofmt` on changed files and local unit tests for the changed packages, unless the user explicitly asks to run `make ci-fast`. Real MySQL, PostgreSQL, shadow, HypoPG, real-index, and bulk tests are all opt-in. Run them only after authorization and after confirming the target is safe.

## Delivery requirements

The final report must include:

- files changed and the resulting behavior
- tests added or adjusted
- verification commands actually run, and their results
- real-database, performance, or version tests that were not run, and why
- whether Golden files, fixtures, thresholds, skips, or timeouts changed
- remaining model limitations, compatibility risks, and follow-up work

Do not commit `tests/*/workloads/results/`, coverage output, logs, temporary database dumps, real configs, or credentials.
