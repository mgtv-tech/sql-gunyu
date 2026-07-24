# AGENTS.md

This file applies to the entire `sql-gunyu` repository and is intended for automated coding agents working on this project.

## Project Scope

`sql-gunyu` is a SQL auditing and optimization recommendation framework written in Go. The current implementation targets MySQL and provides the following core capabilities:

- SQL AST parsing and static rule auditing based on TiDB Parser;
- execution plan analysis based on MySQL `EXPLAIN` / `EXPLAIN FORMAT=JSON`;
- collection of table schemas, indexes, statistics, and sampled data;
- cost estimation for access paths, JOINs, subqueries, sorting, aggregation, CTEs, window functions, and related operations;
- index and SQL rewrite recommendations, together with whole-query global cost comparisons;
- diagnostic messages and agent-level multilingual catalogs;
- a long-term goal of supporting multiple database systems, including MySQL and PostgreSQL.

Optimization recommendations must prioritize SQL semantic correctness. Performance improvements must never come at the cost of changing result sets, `NULL` semantics, duplicate rows, ordering, aggregation results, locking behavior, or the scope of rows affected by DML.

This project does not aim to fully reproduce the MySQL optimizer or precisely replicate its execution plans and cost values. The internal cost/what-if model uses the SQL AST, the current EXPLAIN output, metadata, statistics, and sampled data to construct a constrained set of candidate plans and predict and compare their relative benefits under a consistent model. Internal candidate plans and costs are neither MySQL-native plans produced after candidate indexes are created nor equivalent to actual execution time. Final recommendations must still be validated with database-native EXPLAIN, a shadow environment, or actual testing.

## Repository Structure

- `sqlgunyu.go`, `doc.go`: top-level public capabilities and embedded resources.
- `pkg/mysql/agent.go`: public MySQL entry point responsible for connections, configuration, caching, and localization.
- `pkg/mysql/parser/`: conversion from the TiDB AST to the project's internal AST; investigate syntax-support issues here first.
- `pkg/mysql/explain/`: EXPLAIN parsing, virtual-table construction, and field/condition mapping.
- `pkg/mysql/db/`: MySQL metadata, statistics, sampling, and caching.
- `pkg/mysql/optimizer/`: rule registration, issue diagnosis, recommendation generation, result deduplication, and global cost comparison.
- `pkg/mysql/cost/`: internal cost model, access-path enumeration, JOIN optimization, and what-if physical design.
- `pkg/mysql/helper/`: AST visitors and expression/index helpers.
- `pkg/i18n/`, `pkg/mysql/locale/`, `locales/`: localization infrastructure and translation resources.
- `tests/mysql/mysqltestinit/`: initialization tool for real-database test data.
- `tests/mysql/mysqlplanbench/`: comparison tool for the internal cost model against MySQL costs and execution results.
- `tests/mysql/`: audit and cost regression tests that depend on a real MySQL instance.
- `tests/mysql/workloads/`: canonical SQL workloads, sanitized replay fixtures, and local run artifacts shared across the parser, auditing, cost model, and real-MySQL comparisons.
- `docs/sql_rules.md`: master list of SQL rules; update it whenever a rule's status changes.

The primary analysis pipeline is:

```text
Agent -> Parser -> VirtualTable/EXPLAIN -> DB metadata/statistics
      -> Optimizer rules -> Cost/what-if -> Issues/Suggestions/GlobalCost
```

Before making a change, identify the layer where the issue belongs. Do not bypass a root cause in the parser, metadata, or cost model by adding string-based checks at a higher layer.

## Working Principles

1. Run `git status --short` before starting work and preserve the user's existing changes. Do not reset, overwrite, or opportunistically format unrelated files.
2. Prefer the smallest verifiable change. Unless the task explicitly requires it, do not change public APIs, JSON fields, rule names, Issue types, or default thresholds.
3. Add a test that reproduces the problem before fixing the implementation. Include at least a positive case, a negative case, and relevant boundary conditions.
4. Static AST analysis may report only facts that can be proven from the SQL text. Conclusions that depend on indexes, data volume, selectivity, or the actual plan must come from database metadata or EXPLAIN.
5. Do not present cost estimates as certainties. Explain the estimation sources, comparison scope, and conditions the model cannot represent.
6. Keep output stable and reproducible. Do not generate Issues, recommendations, or golden results based on map iteration order, the current time, or random sampling order.
7. Evaluate performance impact when implementing and reviewing changes. Pay particular attention to algorithmic complexity, repeated computation and memory allocation on hot paths, repeated AST traversal, database round trips, metadata and sampling requests, cache hits and invalidation, and lock contention under concurrency. Avoid unnecessary full scans, repeated parsing, repeated queries, and large-object copies. Changes with potentially significant performance impact must be validated with benchmarks, performance tests, or profiling, and the comparison results must be recorded. Performance optimization must not compromise SQL semantic correctness, diagnostic completeness, or concurrency safety.

## SQL Optimization Correctness Requirements

When adding a rule, rewrite, or index recommendation, check at least the following:

- the SQL statement type and the supported MySQL version range;
- ownership of table names, schemas, aliases, and query blocks;
- `NULL`, three-valued logic, implicit type conversion, character sets, and collations;
- preserved-row semantics of INNER/LEFT/RIGHT JOINs and predicate-pushdown boundaries;
- subquery correlation, scalar constraints, and the differences among `IN`, `NOT IN`, and `EXISTS`;
- deduplication and aggregation semantics of `DISTINCT`, `GROUP BY`, `HAVING`, window functions, and set operations;
- `ORDER BY`, `LIMIT`, OFFSET, and nondeterministic ordering when no explicit order is specified;
- UPDATE/DELETE target tables, WHERE scope, and locking behavior;
- whether the suggested SQL is executable, identifiers are quoted correctly, and index columns are valid.

Index recommendations:

- Index recommendations must also account for existing index prefixes, equality/range/order column ordering, coverage, selectivity, column types, index length, redundant indexes, and write/storage costs. Do not recommend an index merely because a column appears in a WHERE clause.
- Index candidate generation and persistent design selection must not depend on the specific predicate values in the current SQL instance. Evaluate applicability across bound values using the SQL fingerprint, NDV, index-prefix cardinality, and general selectivity. GlobalCost may use the current predicate values to estimate the expected benefit of a selected design for that SQL instance, but it must not use those values to alter the default persistent index design or present model costs as actual execution time.

The `WHOLE_QUERY` result in `global_cost` is the project's consistent internal basis for comparing whole-query candidate designs; access-path-level costs describe only local candidates. Do not mix the two scopes, and do not state that a local or global cost reduction in the internal model means MySQL will necessarily choose that plan, the entire query will necessarily become faster, or actual execution time will decrease by the same proportion.

## Rule and Diagnostic Development

Rule implementations are located in `pkg/mysql/optimizer/`. When adding or modifying a rule:

- use a stable, configurable `Rule.Name()` and declare `SubRules()` correctly;
- return `RequiresAST`, `RequiresExplain`, or `RequiresBoth` according to the rule's data dependencies;
- populate the Issue's `Rule`, `Source`, `Category`, `Type`, `Severity`, `Clause`, table/column, and location fields completely;
- do not generate duplicate Issues from multiple rules for the same root cause; adjust centralized deduplication or post-processing when necessary;
- explain the reason for every recommendation. Generate an executable SQL action only when enough information is available; otherwise provide a qualified explanation;
- place default English messages in Go `i18n.Message` values and add the corresponding Chinese translations to `locales/mysql/zh.toml` or `locales/common/zh.toml`;
- add tests for default English messages, Chinese translations, and request-level language overrides;
- update implementation status, severity, and notes in `docs/sql_rules.md`.

Rule tests should assert stable semantic fields, such as the Issue type, rule name, affected tables/columns, and action, rather than comparing only full description strings that are likely to change.

## Parser, EXPLAIN, and Cost Model

- Parser conversion must preserve the AST structure, field positions, aliases, and query-block information. Unsupported nodes must trigger an explicit reduction in capability or a clear error; they must not silently produce an incorrect AST.
- EXPLAIN mapping must remain compatible with MySQL 5.6+. Check the server version or field availability before using MySQL 8.0-specific fields.
- Select Base, Stats, or Samples metadata levels according to the need. Do not make static or lightweight paths trigger expensive sampling unconditionally.
- Treat objects in shared caches as potentially read concurrently. Do not mutate shareable table information, statistics, index slices, or plan objects in place. Prefer copying before modification during what-if analysis.
- Invalidate the relevant table caches after DDL or test setup changes a table schema. Real-database test cases must declare `TouchedTables` and clean up reliably.
- Cost calculations must guard against missing statistics, zero rows, unknown cardinality, overflow, NaN, and Inf. Fallback results must be conservative and carry a diagnosable reason.
- Cost model changes must cover both the current plan and candidate plans, and must verify access paths, output row counts, index usage direction, and the direction of global cost changes.
- Cost model development should improve general modeling of statistics, cardinality, access paths, and physical operators. Do not add special cases solely to match a particular EXPLAIN value, individual SQL statement, or golden case precisely. Query structures that the model cannot cover reliably must explicitly fall back, reduce confidence, or return a reason why they cannot be evaluated.
- Before updating golden data, confirm that the difference comes from the intended algorithmic change. Do not mechanically rewrite golden files merely to make tests pass.

## Database Safety Boundaries

- Library analysis paths may only parse SQL, read metadata/statistics, and execute EXPLAIN. They must not execute user-provided DML, DDL, or recommended SQL.
- Do not write real DSNs, passwords, production database names, or sampled data to code, logs, documentation, fixtures, or test snapshots.
- Do not run initialization, benchmark, or cleanup commands that modify a database without explicit user authorization.
- `go run ./tests/mysql/mysqltestinit` executes `tests/mysql/bootstrap/init.sql`, which contains `DROP TABLE`; connect it only to a dedicated test schema.
- `tests/mysql/mysqlplanbench` creates and drops test indexes and may create and drop temporary schemas. Run it only against a disposable test database and verify cleanup afterward.
- Index creation, index removal, and other schema changes in integration tests must restore the original state through `t.Cleanup` or an equivalent mechanism.

## Go Coding Guidelines

- Use syntax and standard-library features compatible with Go 1.22.
- Run `gofmt` after modifying Go files, and preserve the existing import grouping and package-naming style.
- Add accurate Go doc comments to exported identifiers. Comments should explain SQL semantics, algorithmic rationale, and non-obvious constraints rather than restating the code.
- Use `%w` to preserve error causes and add context such as the current operation, table, rule, or plan phase. Do not swallow errors that affect the conclusion.
- Long-running database operations must use the caller-provided `context.Context`; do not replace it with an unbounded `context.Background()`.
- Avoid adding global mutable state without a clear reason. Caches and catalogs must have explicit lifetimes, isolation scopes, and concurrency guarantees.
- Compare names according to the project's existing MySQL case-normalization conventions while retaining original names for display.
- Do not introduce unnecessary full-table scans, repeated metadata requests, or full sampling into a single invocation.

## Testing and Verification

Run the following commands from narrowest to broadest according to the scope of the change:

```bash
gofmt -w <changed-go-files>
go test ./path/to/changed/package -count=1
go test ./...
go vet ./...
git diff --check
```

When changes affect concurrent caches, shared catalogs, sampling, or global optimization logic, also run:

```bash
go test -race ./pkg/mysql/... -count=1
```

Tests that do not depend on a real database must run offline by default. Do not introduce network, MySQL, or environment-variable dependencies into ordinary unit tests.

Real-database tests are explicitly opt-in:

```bash
export SQL_GUNYU_MYSQL_TEST_DSN='user:password@tcp(127.0.0.1:3306)/test_gunyu?charset=utf8mb4&parseTime=True&loc=Local'
go run ./tests/mysql/mysqltestinit
go test ./tests/mysql -count=1 -v
```

Related environment variables:

- `SQL_GUNYU_MYSQL_TEST_DSN`: real-database auditing, cost-model, and mysqlplanbench tests;
- `SQL_GUNYU_MYSQL_SHADOW_DSN`: shadow MySQL backend tests.

When the corresponding DSN is not configured, integration tests must skip explicitly rather than fall back to hard-coded credentials.

## Documentation and Delivery

- Update `README.md` when public APIs, configuration options, supported versions, or behavior change.
- Update `docs/sql_rules.md` when rule coverage changes.
- Update the relevant design or test documentation when cost semantics, comparison scope, benchmark cases, or decision thresholds change.
- Do not commit `tests/mysql/workloads/results/`, coverage output, logs, temporary database exports, or local configuration.
- The final report must list the changes made, verification commands run, real-database tests not run and the reason, and any remaining model limitations or risks.
