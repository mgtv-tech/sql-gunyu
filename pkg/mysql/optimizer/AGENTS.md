# AGENTS.md

This file applies to `pkg/mysql/optimizer/`.

## Module Scope

`optimizer` owns SQL audit rules, issue diagnosis, optimization suggestions, result deduplication and sorting, localized messages, and whole-query global cost / what-if comparison.

It consumes results from parser, explain, db, and cost modules. Do not bypass root causes that belong to those lower layers.

## Read Before Editing

Before editing this directory, read:

- the repository root `AGENTS.md`
- this file

Also read these files when relevant:

- rule status: `docs/mysql/mysql_sql_rules.md` and `docs/rules/mysql_rules.md`
- Chinese messages: `locales/mysql/zh.toml`
- global cost / what-if: `pkg/mysql/cost/` and `pkg/mysql/optimizer/testdata/README.md`

## Boundaries

Do not add SQL string special cases in optimizer to work around lower-layer problems:

- SQL parsing and AST conversion issues belong in `pkg/mysql/parser/`
- EXPLAIN parsing and table/field mapping issues belong in `pkg/mysql/explain/`
- schemas, indexes, statistics, sampling, and cache issues belong in `pkg/mysql/db/`
- cost formulas, access paths, JOIN planning, and candidate index design belong in `pkg/mysql/cost/`

## Rule Development

When adding or changing a rule:

- keep `Rule.Name()` stable
- declare `SubRules()` completely
- declare `Requires()` accurately as `RequiresAST`, `RequiresExplain`, or `RequiresBoth`
- populate Issue fields as fully as possible: `Rule`, `Source`, `Category`, `Type`, `Severity`, `Clause`, `Table`, `Columns`, `ExplainLine`, `Message`, `Detail`, and `Suggestions`
- avoid duplicate Issues from multiple rules for the same root cause
- prefer tests that assert stable semantic fields instead of full description strings

Static AST rules may report only facts proven from the SQL text. Conclusions that depend on indexes, row counts, selectivity, statistics, or execution plans must come from EXPLAIN, metadata, samples, or cost results.

## Semantic Safety

Optimization suggestions must preserve SQL semantics. Pay special attention to:

- `NULL` and three-valued logic
- implicit type conversion, character sets, and collations
- preserved-row semantics of LEFT/RIGHT JOIN
- differences among `IN`, `NOT IN`, and `EXISTS`
- `DISTINCT`, `GROUP BY`, `HAVING`, and window functions
- `ORDER BY`, `LIMIT`, and OFFSET
- UPDATE/DELETE target tables, WHERE scope, and locking behavior

When semantic safety cannot be proven, do not emit executable SQL. Provide a qualified explanation instead.

## Index Recommendations

Index recommendations should target the SQL fingerprint and query pattern, not only the literal values in the current SQL instance.

Consider:

- filter, JOIN, sort, and grouping columns that are stable under the SQL fingerprint
- existing indexes and leftmost prefixes
- equality, range, ordering, grouping, and covering-column order
- NDV, cardinality, selectivity, column types, and index length
- redundant indexes, write cost, and storage cost
- whether the index remains reasonable across different bound values

Persistent index design must not be determined by the current SQL literal values. Literal values may be used only to estimate the expected benefit for this specific SQL analysis.

## Global Cost / What-If

`global_cost` and `WhatIf` are whole-query comparisons under the project's internal model. They are not MySQL-native costs and not actual execution time.

Do not claim that:

- MySQL will necessarily choose the candidate plan
- actual query execution will necessarily be faster
- the cost reduction ratio equals runtime improvement

When changing global cost behavior, preserve:

- unchanged logical output semantics
- no NaN, Inf, negative cost, or negative cardinality
- deterministic output independent of map iteration order
- manually reviewed golden diffs; never update snapshots mechanically

## Localization And Docs

When adding or changing diagnostic messages:

- put default English messages in Go `i18n.Message` values
- update Chinese translations in `locales/mysql/zh.toml` or `locales/common/zh.toml`
- update `docs/mysql/mysql_sql_rules.md` and `docs/rules/mysql_rules.md` when rule status, severity, or behavior changes

## Tests

For ordinary rule changes:

```bash
gofmt -w pkg/mysql/optimizer/<changed-go-files>
go test ./pkg/mysql/optimizer -count=1
git diff --check
```

For global cost / what-if changes:

```bash
go test ./pkg/mysql/optimizer -run '^TestGlobalCostGoldenPlans$' -count=1
go test ./pkg/mysql/optimizer -run '^TestGlobalCostWhatIfGolden$' -count=1
go test ./pkg/mysql/optimizer -count=1
```

Real MySQL tests must run only with explicit authorization.
