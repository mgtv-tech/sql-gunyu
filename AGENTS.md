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
- `pkg/postgresql/`: PostgreSQL Agent, Parser, Binder, EXPLAIN, metadata, rules, and HypoPG provider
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

## Workflow

1. Run `git status --short` and preserve any existing user changes.
2. Read the applicable `AGENTS.md`, then read the contribution and testing documents required by the rules above.
3. Trace the execution path to identify the owning layer. Check existing public APIs, rule names, JSON fields, thresholds, and compatibility range.
4. For fixes and capability changes, follow [Evidence-driven fixes and feature development](#evidence-driven-fixes-and-feature-development).
5. Make the smallest verifiable change. Do not opportunistically refactor or reformat unrelated files.
6. Start with the narrowest tests, then widen the verification scope.
7. Check impact on semantics, performance, concurrency, determinism, compatibility, and database safety.
8. In the final report, include the changes, verification, tests that were not run, and remaining risks.

Do not change public APIs, JSON contracts, rule names, Issue types, default thresholds, or supported versions unless the task explicitly requires it.

## Evidence-driven fixes and feature development

Apply this workflow to defect fixes and to new or changed capabilities. Select checks for the affected layers and acceptance scope. `docs/testing.md` defines the test requirements.

### Trace the execution path

- Start with the failing case and expected behavior for a defect, or the requested behavior and representative cases for a capability. Trace the actual execution path to the first point where behavior diverges from the contract or the required capability is missing.
- For SQL analysis, trace the relevant query block, bindings, statistics source and population, and operator behavior. Determine whether the required evidence was never produced, was lost in transit, was misapplied by a consumer, exceeded what the model can represent or use, or was unavailable because a collection or evaluation budget was reached. State the evidence for the diagnosis and make the change in the owning layer.

### Derive a general rule before implementing it

- Before editing the implementation, state the required invariant, the layer or operator that owns it, and the preconditions the implementation can check. Explain how those preconditions justify the proposed transformation, estimate, or candidate decision. For an estimate, give the formula or heuristic, its assumptions, and the input population it describes. Specify the applicable rejection or fallback when a precondition fails or evidence is missing.
- Where relevant, check predicate selectivity, populations before and after filtering, column correlation, join match multiplicity and NULL extension, correlated-subquery invocation counts, and index access work and cost. Verify claims about version-specific database behavior against official documentation, the relevant database source code, or native EXPLAIN for the target version, using the form of evidence that supports the claim.
- Treat each workload query as a reproducer. Do not recognize individual cases in production through a case ID, SQL text, query digest, table, column, or index name, fixed literal, or fixture-specific data. This also prohibits matching an AST or plan fingerprint built from incidental features such as predicate position, alias count, or nesting depth. Justify each query shape restriction through SQL semantics, access path requirements, or the applicability of the evidence.
- Establish applicability through bound expressions, relational operators, required physical properties, catalog constraints, dialect capabilities, and statistics for the relevant population. A narrow rule is valid when its justification holds for every input that satisfies its guards. Literals may participate in semantic proofs such as constant folding and in value-dependent selectivity estimates, subject to the persistent index design constraint below. Limit the change to operators and layers supported by the evidence.
- Do not force a candidate or recommendation to win, prune competing paths, or add a row-count or cost correction solely to match an expected plan or report. Justify changes to candidate eligibility, pruning, and scoring with checkable preconditions and apply the rule consistently to every eligible input. If passing the original case is the only justification, stop that implementation, report the missing proof or evidence, and follow the existing fallback where applicable.

### Respect statistical evidence and budgets

- Separate proven derivations, estimates that depend on stated assumptions, and cases with insufficient evidence. Check the provenance of statistics and whether they describe the relation, binding, and operator population being estimated, including any filtering, join, or NULL extension that defines that population. For correlated columns, use applicable joint evidence or state the approximation and the conditions under which it is valid.
- When trustworthy evidence is missing, identify what is missing and the first point where it became unavailable. Follow the existing contract for errors, unevaluable results, or fallback. Do not invent statistics, bypass budgets, relax thresholds, or change expected results to make a case pass. For an intentional budget change, provide evidence of resource use and verify behavior below, at, and above the limit.

### Verify the rule and its impact

- For a fix, first add and run a regression that fails on the old implementation for the diagnosed reason, following the regression guidance in `docs/testing.md`. For a feature, test the required behavior and its boundaries. Establish the expected result independently of the changed implementation, for example with a derivation, enumeration over controlled data, or authorized native database evidence. Include a qualifying variant and a nearby counterexample that breaks a necessary precondition and exercises the applicable rejection or fallback.
- For an optimizer change, test a qualifying variant outside the original workload case. Vary an incidental feature that could cause specialization, such as expression layout, relation bindings, or data distribution, while preserving the rule's preconditions. Assert the same rule applies and derive the expected result independently from the variant's inputs, allowing estimates or candidate rankings to change when the inputs justify it. When testing structural generalization, vary the structure itself.
- For what-if changes, isolate the hypothetical change and compare baseline and candidate under the same query, statistics, and configuration. Check output row counts, access paths, read work, index use, and cost direction. Verify the applicable outcome when a candidate remains unused or offers no modeled benefit.
- Run the affected acceptance cases before and after the change on the same frozen inputs within the authorized test scope. Record recoveries, new failures, changes in the first cause of failure, and material plan or cost changes by case. If a comparison is unavailable, record the missing input or evidence.
- In the delivery report, state the root cause or capability gap, the general rule and its applicability, and the evidence obtained or still missing. Explain why the qualifying variant is covered and why the counterexample is rejected or falls back. Distinguish internal model estimates, native EXPLAIN estimates, and measured database results. If frozen inputs cannot verify a real scenario, identify the missing evidence, the population it must describe, and the minimum additional collection needed.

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
