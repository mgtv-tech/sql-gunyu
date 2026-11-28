# Testing Architecture and Safety Specification

## CLI batch acceptance

Run `go test ./cmd/sql-gunyu -count=1` for dialect boundaries, direct SDK comparisons, gate counts, file delivery, cancellation and frozen connected reports. Build with `go build -o bin/sql-gunyu ./cmd/sql-gunyu`, then run `bash tests/release/cli_smoke.sh "$PWD/bin/sql-gunyu"` to check the executable and its exit codes.

With explicit authorization for disposable database creation, `python3 tests/release/cli_live.py "$PWD/bin/sql-gunyu"` creates fresh loopback-only containers using locally available `mysql:8.0.46` and `postgres:17.10-trixie` images. It exercises DSN selection, permission loss and continued analysis, checks native plans, compares object and row snapshots around DML, and inspects server statement logs before removing the containers. The CLI release workflow verifies checksums and runs both offline dialect samples against downloaded draft assets on all four native targets.

## MySQL offline acceptance

Static, Dynamic, Analyze, fixture lint, cost contracts, and recorded replay have
independent Make targets. CASE selects literal scenario ID prefixes; zero
matches fail. The aggregate rejects CASE, attempts every stage even after a
failure, and returns nonzero if any stage fails.

Grouped scenarios, shared inputs, and current coverage manifests live under
`tests/mysql/testdata/`. `make test-matrix-lint` checks current case/run/assertion
ownership and registry drift; it does not depend on migration ledgers or process
reports. Live-only contracts are linted as assets, not counted as offline passes.
The retained live command is `tests/mysql/cmd/live_acceptance/`; offline targets
run its unit tests, never its database-writing entry point.

Sampled-statistics and positive-recommendation cases provide bounded synthetic
evidence, not native-plan or release qualification. Recorded replay compares
reviewed model expectations while preserving independent semantic and native
mismatch checks. No failure may be waived to declare test organization complete.
See [the MySQL test guide](../tests/mysql/README.md) for commands, coverage
boundaries, replay expectations, and opt-in live safety requirements.

This document defines the testing goals, layering, minimum requirements, and acceptance criteria for `sql-gunyu`. It serves as the single source of truth for the project's testing specifications.

`CONTRIBUTING.md` outlines contribution requirements for human contributors, while `AGENTS.md` translates this specification into operational constraints for automated agents. Neither should duplicate or define an alternative testing standard.

## Testing Goals

The test suite must prove more than just "the code runs." It must demonstrate that:

- SQL is correctly parsed, bound, and resolved to the proper query block;
- Audit findings consume only their declared evidence;
- Recommendations do not silently alter SQL semantics;
- EXPLAIN plans, metadata, and statistics are interpreted correctly across supported database versions;
- The cost model is stable, bounded, and diagnostic within its defined scope;
- Whole-query baseline and candidate plans are compared within the identical model, scope, and unit;
- Public results, Issues, recommendations, and error contracts remain stable;
- Outputs are deterministic, concurrency-safe, and deliver acceptable performance;
- Real-database tests never pollute or misoperate non-test environments;
- Supported versions and public capabilities have continuous verification evidence.

Replicating every plan and exact numeric cost produced by native database optimizers is not a project goal. Discrepancies between models must be expressed through applicability boundaries, confidence levels, unevaluable states, and calibration evidence, rather than masked with ad-hoc workarounds for individual SQL statements.

## Core Principles

### Semantic Correctness First

Performance recommendations must never alter:

- Result rows and values;
- `NULL` semantics and three-valued logic;
- Duplicate rows and deduplication semantics;
- Aggregation and window function calculations;
- Explicit ordering, including sort direction and NULL ordering;
- DML target relations and affected scopes;
- Transactions, locking, and concurrency behaviors.

### Consistent Evidence Scope

- Static rules must rely solely on facts provable from the SQL text;
- Conclusions requiring schema, indexes, data volume, or selectivity must consume metadata and statistics;
- Conclusions requiring actual access paths must consume EXPLAIN;
- Local access-path costs and whole-query costs must not be conflated;
- Costs from different providers, model identities, scopes, or units must never be directly compared.

### Offline by Default

Standard `go test ./...` invocations must succeed without network connectivity, live databases, or configured DSNs. Pure real-database tests must use dialect-specific integration build tags; files that cannot currently carry separate tags because they share test helpers with offline Golden suites must explicitly skip when DSNs are absent. Real databases, shadow databases, HypoPG, real index creation, bulk loading, and fixture capture are all strictly opt-in.

### Stable and Reproducible Output

Test and production outputs must never depend on:

- Map iteration order;
- Current system time;
- Random number generators without a fixed seed;
- Ephemeral database object OIDs;
- Unstable hostnames, roles, or schemas;
- Non-deterministic sampling return order.

## Test Layering

### Unit Tests

Verify pure functions, AST transformations, binders, rules, selectivity formulas, cost operators, renderers, caches, and error boundaries. Unit tests must be fast, pinpointed, and offline by default.

### Component Tests

Verify multi-module compositions within the same dialect, such as parser + binder, EXPLAIN + metadata, optimizer + cost, and Agent + locale.

### Offline Regression

Verify complete plan trees, public results, determinism, and reviewed behaviors using canonical workloads, sanitized fixtures, and Golden files.

### Real-Database Integration

Connect to explicitly authorized disposable databases to verify server versions, catalogs, native EXPLAIN plans, real index behaviors, providers, cleanup procedures, and object leaks.

### Differential and Calibration Testing

Compare internal models against native database EXPLAIN plans, plans before and after real index creation, or controlled execution outputs. Tests must explicitly distinguish:

- Structural consistency;
- Cost direction consistency;
- Index usage consistency;
- Numeric errors within declared tolerance boundaries;
- Explicitly unevaluable conditions;
- Semantic consistency of actual query results.

### Non-Functional Testing

Covers race conditions, concurrency, performance, scalability, fuzzing, fault injection, security, and compatibility.

## Tests for the Changed Layer

| Changed Layer | Minimum Test Scope |
|---|---|
| Public API / Result Model | Compilation contracts, JSON tags, omitempty semantics, error types, stable ordering, backward compatibility |
| Parser / AST | Valid syntax, invalid syntax, boundary cases, positions, raw text preservation, aliases, query blocks, unsupported AST nodes |
| Binder / Resolver | Schema resolution, case folding, quoted identifiers, ambiguities, shadowing, CTEs, LATERAL joins, correlated subqueries |
| Audit Rules | Positive cases, negative counterexamples, boundary conditions, disabled configurations, evidence prerequisites, stable Issue fields, deduplication, localization |
| EXPLAIN | Supported versions, missing fields, unknown node types, nested plans, DML, malformed payloads, degradation |
| Metadata / Statistics | Collection levels, permission denials, missing statistics, empty tables, partitions, extended statistics, sampling, caching |
| Index Suggestions | Column ordering, prefix rules, covering indexes, redundancy, data types, lengths, collations / operator classes, executable DDL, safety fallbacks |
| Cost / What-If | Baselines, candidates, operators, selectivity, row counts, index utilization, directionality, units, model identity, numeric guards |
| Agent | Offline static auditing, connected analyze, request options, localization, capabilities, error mapping, cache invalidation |
| Concurrency / Caching | Race detection, shared object isolation, invalidation, TTL / capacity bounds, identical request stability |
| Performance Hot Paths | Benchmarks, allocations, algorithmic complexity, database round-trips, scale boundaries |

Test scope cannot be determined solely by file location. Modifying public behavior must also cover higher-level Agents and APIs; modifying underlying models must also cover candidate plans consuming those models.

## Regression Tests

Defect fixes must introduce regression tests that fail on the old implementation and pass on the new one.

Regression tests should generally include:

- A positive case directly reproducing the defect;
- A negative counterexample that must not trigger the defect behavior;
- Boundary conditions related to the defect;
- Explicit assertions on error or degradation reasons where applicable;
- Agent/API level assertions whenever public behavior is affected.

Tests must target the root cause rather than merely asserting against description strings. When adding an automated test is infeasible, the PR must document the rationale and provide alternative verification evidence.

## Parser and Binder

Parser tests must verify:

- Statement types and dialect-specific syntax;
- AST structure, field positions, and raw text preservation;
- Schemas, tables, aliases, and query block IDs;
- Predicate, projection, ordering, grouping, and limit evidence;
- DML target and source relations;
- Explicit errors or capability degradation for unsupported syntax nodes;
- Public behaviors for multi-statement and parameterized SQL.

Binder/Resolver tests must cover:

- Quoted/unquoted identifiers and database case-folding rules;
- Default schema and search path resolution;
- Identical table names, alias shadowing, and ambiguous column references;
- CTEs, derived tables, LATERAL joins, and correlated parent scopes;
- Wildcard expansion and projection alias visibility scopes;
- DML source vs. target ownership.

## Rules and Diagnostics

Every newly added or modified rule must account for:

- Positive matching cases;
- Negative counterexamples;
- Minimum boundary conditions and threshold edges;
- Disabled configuration and custom threshold overrides;
- Accuracy of `RequiresAST`, `RequiresExplain`, or `RequiresBoth`;
- Stable fields: `Rule`, `Source`, `Category`, `Type`, `Severity`, `Clause`, schema/table/column, and location;
- Recommendation `Reason`;
- Presence of executable actions, or their safe absence upon degradation;
- Deduplication and deterministic ordering across multiple rules;
- Default English, Chinese translations, and request-level language overrides.

Rule tests should prioritize asserting on stable semantic fields rather than expecting every test to match description strings verbatim. Localization tests must verify that the requested target language is actually applied, rather than merely checking for non-empty strings.

Expression ownership regressions must cover wrapped columns with identical names on both sides of a self-join, alias shadowing, ambiguous columns, partial interpretation of OR clauses, and JOIN preserved sides. Verify original operand positions, boolean branch sources, merging of same-side scans alongside opposite-side preservation, deduplication of repeated diagnostics, as well as JSON serialization, cloning, and request language overrides. PG16/17 real-database gates must verify native scan nodes and existing index keys, ensuring candidate sources are not treated as proof of adoption.

## Index and SQL Suggestions

Index candidate tests must cover:

- Column order across equality, range, join, order, group, and covering clauses;
- Existing indexes and leftmost prefixes;
- Multiple single-column indexes vs. composite indexes;
- Unique, partial, expression, included columns, and index access methods;
- Data types, lengths, character sets, collations, and operator classes;
- Low selectivity, missing statistics, and unknown cardinality;
- Redundant indexes, write amplification, and storage overhead;
- Quoted identifiers and parseable generated SQL;
- Ensuring persistent index designs do not depend on literal predicate values;
- Suppressing executable actions when evidence is insufficient.

SQL rewrite tests must prove semantic equivalence of query results. When equivalence cannot be proven, recommendations must remain purely explanatory.

## EXPLAIN, Metadata, and Statistics

EXPLAIN tests must use real or vetted fixtures from supported database versions and cover:

- Common scan, join, sort, aggregate, subquery, CTE, window, set, and DML nodes;
- Nested and parallel execution plans;
- Partitioning and runtime partition pruning;
- Unknown and engine-extended nodes;
- Missing version-specific server fields;
- Empty, malformed, or partial response payloads;
- Safe execution prefixes omitting `ANALYZE`.

Metadata/Statistics tests must cover:

- Varying collection tiers: Base, Stats, Samples;
- Insufficient permissions, invisible statistics, and partial catalog visibility;
- Empty tables, zero pages, unknown cardinality, and stale statistics;
- Histograms, MCVs (Most Common Values), NDV, correlation coefficients, and extended statistics;
- Partition parent/child hierarchies and index families;
- Cache key components: database, role, profile, session settings, and snapshot identity;
- Defensive copying, invalidation scopes, and concurrent reads.

For MySQL sampled index cardinality, compare permutations of the same key set on frozen rows. Include partially projected rows, SQL NULL, mixed catalog and sampled marginals, and wider keys with an unavailable intermediate estimate. Verify collision counts by enumerating row pairs independently. Compare estimation error against an enumerated population and report timing and allocations separately for complete and partial projections. Run `go test ./pkg/mysql/db -run '^$' -bench '^BenchmarkSampledIndexPrefixes(ByEvidence|BlockSample)$' -benchmem` for the two- and four-column workloads.

Lightweight or static analysis paths must never unconditionally trigger expensive statistics collection or sampling purely for testing convenience.

## Cost and What-if

MySQL verifies its internal cost model. PostgreSQL compares what-if scenarios against native EXPLAIN outputs within a dedicated session via HypoPG on identical SQL. Both dialects preserve native planner row estimates independently. Semantic correctness of actual query results is verified through separate SQL execution suites.

String page sample regressions for MySQL ordered EXISTS must cover full text comparisons, PAD SPACE vs. NO PAD collations, SQL NULL denominators, and fallbacks when columns are missing, text is invalid, zero hits occur, explicit COLLATE clauses appear, or collations are unknown. The plan cache must differentiate character sets and collations that affect comparison semantics.

MySQL equality row count estimation must distinguish page sample zero hits from missing values proven by full histograms. Zero hits fall back to index statistics, histograms, or column statistics. Fallback average frequency cannot serve as evidence of bound value frequency for ordered EXISTS. Baseline and hypothetical index replay must separately verify row counts, whether probes are constructed, and quantification and DDL publication.

Agent sampling regressions for MySQL 5.7 must cover sample counts and cache reuse when a regular window yields entirely zero hits, and verify same-snapshot evidence and publication fallback for whole-query order key comparisons.

Publication safeguard regressions for MySQL FirstMatch must cover cases where the driving side defers outer binding and non-unique ref lacks conditional distribution for supplied keys, thereby using average fanout or fallback estimates. Independent what-if evaluation must retain the plan, adoption evidence, and workload estimates. When swapping the order of bound key segments, verify whether the populations represented by statistics remain identical. Control groups must cover regular single-layer correlated probes, unique point lookups, LooseScan safeguards, and independent benefit attribution across alternative action sets.

Driving direction comparison for MySQL nested positive `EXISTS` must hold index design and statistics fixed, separately verifying costs and logical outputs for each qualifying path after deduplication, sorting, and `LIMIT/OFFSET`. Semantic counterexamples must cover cross-order, cross-tenant scenarios, multiple hits for the same outer row, and distinct outer rows sharing identical projected values. Sparse profiles must fix the total hit count while varying hit positions within the sort key, recording the actual outer rows consumed, model estimates, and final publication decisions. Outer row counts, hits, empty order lookups, and all detail point lookups prior to success must be collected independently across the entire population and the target prefix. Verify the three outcomes on identical data: supplementary sampling, no supplementary sampling, and stale fingerprint; independently verify full probe and sort inputs for ordered prefixes and regular hash joins.

Detail-first correlated `EXISTS` must distinguish local equality prefixes from externally supplied correlation keys. When a covering index is read independently by local equalities, verify the actually adopted key ordering, exactly one primary key lookup per qualifying detail, deduplication by primary key, and whole-query output. Duplicate detail rows do not reduce charged lookup counts. If covering keys are missing or disjunction occurs, it must fall back to generic candidates.

Independent materialization paths must separately verify qualifying intermediate rows, intermediate rows with qualifying details, all joined row pairs including duplicate witnesses, and deduplicated counts of full correlated tuples. Fixed inputs must verify miss point lookups, outer prefixes, blocking build, and published suggestions, using native trace evidence to verify search pruning, sorting, and covering index re-checks.

PostgreSQL internal cost model development, model replay, and calibration are maintained on the `dev/pg_cost_model` experimental branch.

Partial failure regressions for HypoPG must separately verify single and composite decisions, attempt failures vs. un-evaluated budgets, same-snapshot comparisons following savepoint recovery, and stopping evaluation upon timeout or cancellation. If outer rollback, reset, or savepoint recovery fails, comparisons from that session must not be published. PG16/17 real-database gates must verify server-side candidate errors, subsequent scenarios, and absence of residual hypothetical indexes after connection reuse; equal or increased costs may use stable offline evidence.

Composite quantified recommendations must verify whole-query baseline and candidate plans, the two committed actions and their adopting nodes, exact references for quantified metrics and composite evaluations, and individual evidence for each member. PG16/17 real-database gates must cover cases where both members are adopted and where only one member is adopted. Offline regressions must cover individual costs being equal or lower, missing independent comparisons, budget truncation, determinism, and JSON round-trips.

Cost tests must verify at minimum:

- Baseline and candidate share identical provider, model identity, scope, and unit;
- Access paths, physical operators, and complete plan trees;
- Output rows, cost rows, rows examined, and preserved row boundaries;
- Indexes actually utilized, not merely candidate lists;
- Whole-query total cost directionality;
- Explicit status when candidates are unused, provide no benefit, or are unevaluable;
- Defensive guards against missing statistics, zero rows, unknown cardinality, overflow, NaN, Inf, and negative numbers;
- Cache identity, candidate fingerprints, and input order determinism;
- Scope clarifications distinguishing DML read work from index maintenance write costs.

Numeric matching must never be achieved by injecting ad-hoc special cases for individual SQL statements, specific EXPLAIN values, or Golden cases.

## SQL Semantic Validation

All recommendations and model changes must be evaluated against applicable scenarios for:

- `NULL`, `IS NULL`, and null-safe comparisons (`<=>`, `IS NOT DISTINCT FROM`);
- Nullable outputs inside `NOT IN` predicates;
- Preserved row semantics across INNER, LEFT, RIGHT, and FULL OUTER JOINs;
- Safe pushdown boundaries for predicates;
- Scalar, correlated, and uncorrelated subqueries;
- `DISTINCT`, set deduplication, and duplicate row preservation;
- Aggregation, HAVING clauses, and window frame definitions;
- Outermost ordering, NULL ordering, LIMIT, and OFFSET;
- Target relations and multi-source matching in UPDATE, DELETE, and MERGE;
- Row-level locking, NOWAIT, SKIP LOCKED, and transaction semantics.

Internal model tests must verify at minimum that logical output rows do not change across candidate physical designs. Real execution tests must compute NULL-aware checksums; checksum calculation must be order-sensitive when an explicit outer ORDER BY is present, and normalize row ordering otherwise.

DML semantic tests may execute only within explicitly authorized and isolated test harnesses, and must verify affected row counts, final states, rollbacks, and locking boundaries.

## Dialect and Version Matrix

Every publicly supported database version must have explicit verification evidence. Version testing must cover at minimum:

- Minimum supported version;
- Major compatibility milestones;
- Current stable versions;
- Version-specific syntax, EXPLAIN fields, catalogs, and cost parameters;
- Verification that connected server versions match CI matrix targets.

Current PostgreSQL profiles target versions 16 and 17 and must be executed in separate jobs; PG17-only tests must never leak into PG16 jobs. MySQL must maintain corresponding matrices for minimum and current supported versions based on its public support commitments.

Pinned patches/images are used for reproducible calibration; floating majors are used to detect behavioral shifts in newer patch releases. Floating run results must never automatically rewrite fixtures.

## Golden and Fixture

Golden files are suited for locking down stable output representations and plan structures, but they cannot replace a correctness oracle.

Every Golden file or fixture update must:

- Be triggered by intentional changes in implementation, contracts, or database versions;
- Use fixed versions and a clearly documented generation procedure;
- Review the first semantic divergence before deciding to update;
- Re-run successfully with update flags disabled following generation;
- Retain unevaluable states and mismatch metadata without disguising failures as successes;
- Enforce stable identities, stripping ephemeral OIDs, schemas, hostnames, roles, and timestamps;
- Exclude DSNs, passwords, sample data rows, and production identifiers.

Plans, costs, and calibration expectations recorded from live databases must be strictly bound to dialect, exact server version, profile, and model revision. Any mismatch between fixture directory version and embedded payload version must fail immediately, without falling back to expectations from other patches or major versions. Purely internal model expectations may declare explicit half-open version ranges, but any single input must match exactly one expectation; missing matches or overlapping ranges must fail.

Real-database cost tolerances, directionality, index usage, and semantic checksums must be governed by independent assertions, rather than passing solely on the condition of matching previous Golden files.

Locally generated run artifacts must be written to explicit results or temporary directories and never committed to the repository.

## Real-Database Safety

Real-database tests must:

- Execute only when an explicit DSN is provided;
- Validate database engine type, server major version, and target profile;
- Restrict operations to explicitly designated, disposable databases/schemas;
- Reject unauthorized remote DDL by default;
- Use controlled, recognizable naming conventions for test-created objects;
- Validate target environment safety before executing mutations;
- Enforce bounded context timeouts;
- Restore environment state using `t.Cleanup` or equivalent teardown mechanisms;
- Fail the test if cleanup fails;
- Inspect and audit leftover schemas, tables, and indexes upon test completion;
- Never log or print DSNs, passwords, or sensitive catalog contents.

Library analysis code must never execute user SQL. Test harnesses may create test objects or execute recommended DDL within authorized boundaries, but must remain strictly isolated from library runtime code.

PostgreSQL strict HypoPG gates also include permissions, statistics, and request boundaries: verify schema/statistics/DML permissions using disposable restricted roles, and verify authentic cancellation, request deadlines, and server statement timeouts under lock wait conditions. Must assert preservation of completed diagnostics, structures, and available native comparisons, while ensuring subsequent stages/candidates are no longer executed; incomplete catalog snapshots must not be cached. Tables without collected statistics must retain unknown row counts rather than fabricating zero rows or arbitrary costs. Test-dedicated roles must be created, cleaned up, and audited within authorized isolated databases; standard offline tests must never implicitly create roles.

## Determinism and Concurrency

Determinism tests must verify:

- Repeated execution on identical inputs yields byte-for-byte or semantically identical outputs;
- Inverting the order of relations, candidates, statistics, or registration does not alter output;
- Fingerprints are sensitive to semantic shifts while remaining invariant to extraneous ordering;
- Sorting and deduplication never depend on map iteration;
- Fixture and report serialization is deterministic.

Modifications to shared caches, catalogs, providers, statistics, and plan objects require:

- Concurrent request testing;
- Copy/aliasing safety tests;
- Cache invalidation tests;
- Race detection via `go test -race`.

## Performance and Scale

Changes with potential impact on hot paths must be evaluated for:

- Parser and binder throughput;
- Whole-query candidate search overhead;
- Join enumeration and combinatorial complexity;
- Redundant AST and plan tree traversals;
- Metadata round-trip latency and batching efficiency;
- Cache hit rates and lock contention;
- Allocations and deep-object copying;
- Very large tables, wide rows, massive candidate spaces, and deeply nested SQL.

Performance comparisons should use identical hosts, Go versions, database versions, datasets, and configuration parameters. Reports must log execution time, allocations, and test scopes, and must never equate database cost with elapsed execution latency.

The repository provides `make benchmark` to run offline benchmarks across the MySQL parser, shared metadata cache, and PostgreSQL parser. Scheduled CI executes this target to maintain reproducible timing and allocation benchmarks; cross-run comparisons require pinned runners and dedicated thresholds, rather than treating shared-runner jitter as regressions.

MySQL positive `IN` can be benchmarked independently via `go test ./pkg/mysql/cost -run '^$' -bench '^BenchmarkPositiveInCost$' -benchmem`. This benchmark reuses parsed predicates and conjunct conditions, covers 4 or 128 distinct integer literals plus a NULL, and simultaneously measures selectivity estimation and composite index prefix matching.

## Fuzz, Property-Based, and Fault Injection Testing

Target entry points well-suited for fuzzing or property-based testing include:

- SQL parsers and AST converters;
- EXPLAIN JSON decoders;
- Identifier and index DDL renderers;
- Fixture and manifest loaders;
- Selectivity formulas and numeric guards;
- Plan normalization and fingerprinting algorithms.

Critical invariants include: no panics, no out-of-bounds indexing, no NaN/Inf generations, deterministic output, adding candidates does not alter logical semantics, and explicit degradation upon unrecognized inputs.

Fault injection should cover context cancellations, deadline expirations, database disconnections, permission errors, partial responses, cleanup failures, provider reset/rollback failures, and stale cache identities.

## CI Layering

### Pull Request

Standard PR checks should execute:

- Formatting and diff checks;
- `go vet`;
- All offline test suites;
- Golden file and fixture replay;
- Race detection (`go test -race`).

Live database smoke testing is not a default requirement for standard PRs. Only changes modifying connectivity, catalog querying, native EXPLAIN parsing, providers, or cleanup contracts—and where CI provides a secure, disposable database—should trigger dialect-specific live smoke tests.

### Nightly

Nightly builds are suited for:

- Complete database version matrices;
- Shadow database and HypoPG runs;
- Comprehensive real-index test matrices;
- Extended fuzzing sessions;
- Benchmark and scale regression suites;
- Dependency vulnerability and static security scans.

### Release

Prior to release, verify:

- All supported database versions pass;
- Canonical workloads are complete;
- Real plans, cost directions, and declared calibration ranges pass;
- Semantic checksums pass;
- Zero non-whitelisted skips exist;
- Teardown cleanup and leftover object audits pass;
- Publicly documented support ranges match automated test evidence.

## Skip, Failures, and Thresholds

- Offline tests must never skip due to missing environment variables or external dependencies;
- Real-database tests may skip only when the corresponding DSN or explicitly optional database extensions are absent;
- When CI provisions a target database, version or capability mismatches must fail rather than skip;
- Cleanup failures, leftover objects, semantic discrepancies, and mismatched provider identities must fail;
- `CHECK` assertions, warnings, and informational report fields cannot substitute for release gates;
- Relaxing error tolerances, coverage metrics, performance benchmarks, timeouts, or other thresholds requires explicit rationale and review.

CI is encouraged to audit test skips via `go test -json` to prevent tests from appearing green when critical integration paths were silently bypassed.

## Test Organization

- Colocate unit tests alongside their implementation packages;
- Place cross-module real-database tests under `tests/mysql/` or `tests/postgresql/`;
- Assign stable case IDs to canonical workload cases;
- Organize fixtures and Golden files in subdirectories segregated by dialect, database version, and intent;
- Name tests after the behavior and boundary being exercised rather than raw function names;
- Ensure each case in table-driven tests has a distinct, stable name;
- Write ephemeral test outputs to `t.TempDir()` or explicit `results/` directories;
- Fixture generators must never overwrite existing evidence unless authorized by explicit update flags.

## Common Verification Workflows

Default offline verification:

```bash
gofmt -w <changed-go-files>
go test ./path/to/changed/package -count=1
go test ./... -count=1
go vet ./...
git diff --check
```

Shared state or global optimization:

```bash
go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1
```

Fast offline checks for everyday development and pre-commit:

```bash
make ci-fast
```

When diagnosing a specific layer or validating a single database engine, use `make test-mysql-static`, `test-mysql-dynamic`, `test-mysql-cost`, `test-mysql-whatif`, and the corresponding `test-postgresql-*` targets; `make test-mysql-offline` and `make test-postgresql-offline` aggregate offline suites per dialect.

This command executes `go vet`, all offline unit and component tests, external fixture replay, and diff checks.

Complete offline verification prior to submitting a PR:

```bash
make ci
```

This target encompasses `make ci-fast` and additionally executes race detection.

PR CI executes `ci-fast` and `test-race` in parallel across two independent jobs; do not invoke `make ci` (which includes race detection) inside the `ci-fast` job to avoid duplicate race testing.

For live database commands, environment variables, and safety protocols, refer to `tests/mysql/README.md`, `tests/postgresql/README.md`, and the `Makefile`. Explicit authorization is mandatory before running any command that performs database mutations.

## Delivery Report

Final delivery reports from contributors and automated agents must document:

- Scope of changes and owning layer;
- Newly added or adjusted tests;
- Exact verification commands executed and their outcomes;
- Unexecuted real-database, version matrix, race, fuzz, or performance benchmarks and the rationale;
- Any adjustments to Golden files, fixtures, thresholds, skips, or timeouts;
- Relevant database engine and toolchain versions in the test environment;
- Current unevaluable scopes, model limitations, and residual risks.
