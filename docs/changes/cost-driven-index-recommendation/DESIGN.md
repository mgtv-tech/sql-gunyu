---
title: Cost-Driven Index Recommendation - Architecture & Target Design
status: Implemented offline; live qualification 12/13 passing
last_verified: 2026-10-29
---

# Cost-Driven Index Recommendation: Architecture & Target Design

## 1. Purpose and Architecture Direction

This document defines the architectural target and design rationale for the
Cost-Driven Index Recommendation subsystem in `sql-gunyu`.

The governing architectural direction is:

> **Keep Logical IR as the semantic and evidence authority.** Separate candidate
> generation, semantic access-path analysis, whole-query cost search, and
> evidence-based explanation. Admit legal candidates without a fixed
> distinct-ratio veto; recommend physical designs based on attributable cost
> benefit and explicit evidence quality.

These four responsibilities are complementary, not competing solutions:
1. **Candidate Generation**: Proposes legal candidate shapes based on query patterns.
2. **Access Analysis**: Validates semantic feasibility and evaluates physical access paths.
3. **Whole-Query Cost Search**: Evaluates total query work across operators and designs.
4. **Evidence-Based Reporting**: Attributes decisions truthfully with exact action provenance.

Detailed component implementation is documented in [IMPLEMENTATION.md](IMPLEMENTATION.md);
live database qualification and verification results are in [VALIDATION.md](VALIDATION.md).

## 2. Scope, Ownership, and Safety

- **Primary implementation owner**: `sql-gunyu`, specifically MySQL diagnostics,
  candidate generation, access analysis, what-if search, and report projection.
- **DB-GunYu2 integration**: DB-GunYu2 transports analysis reports. It displays
  recorded facts and decisions and must not infer JOIN roles or compute independent
  recommendation decisions.
- **Engine extensibility**: MySQL access capabilities and cost behaviors belong in
  the MySQL implementation (`pkg/mysql/`), not in generic report or business logic.
- **Hypothetical indexes**: A hypothetical index is an in-memory physical-design model.
  It never executes DDL or modifies target database schemas.
- **Production safety**: Implementing or validating the model must not execute
  unauthorized DDL, run target queries, execute `EXPLAIN ANALYZE`, or alter database
  settings on shared or production instances. Real qualification requires explicitly
  authorized, isolated, and disposable test infrastructure (see [VALIDATION.md](VALIDATION.md)).
- **Credential safety**: Do not write session cookies, tokens, DSNs, private endpoints,
  or private response snapshots into code, tests, fixtures, or documentation.

## 3. Background and Motivating Incident

In slow-SQL analysis of a complex workload, a hypothetical index on `order_items.sku_id`
was rejected because the column had low cardinality: 2,000 distinct values across
approximately 797,819 rows (a distinct ratio of 0.250683%). The diagnostic message
claimed that this low distinctness was the reason the baseline access path was retained.

Concurrently, the report mislabeled `order_items` as a driven table missing a JOIN index,
even though native execution plans accessed `order_items` first in both branches.
Furthermore, an index on `price` was recommended despite having an even lower NDV (50),
and the final 82% cost reduction of the selected design was presented without giving
independent attribution for `sku_id`.

### 3.1 Sanitized Motivating Query

The following sanitized query preserves the relational structure of the incident:

```sql
SELECT COUNT(*)
FROM (
    SELECT o.id
    FROM orders AS o
    INNER JOIN order_items AS i ON i.sku_id = o.user_id
    WHERE o.note LIKE 'prefix-a%'
      AND o.amount > 15.00
      AND i.price >= 10.00 AND i.price < 22.00
    UNION
    SELECT o.id
    FROM orders AS o
    INNER JOIN order_items AS i ON i.sku_id = o.user_id
    WHERE o.note LIKE 'prefix-b%'
      AND o.amount BETWEEN 40.00 AND 90.00
      AND i.qty = 5 AND i.price < 18.00
) AS u;
```

### 3.2 Observed Schema and Statistics

| Object | Observed Information |
|---|---|
| Engine | MySQL 8.0.36 |
| `orders` | ~298,785 rows |
| Existing `orders` indexes | `PRIMARY(id)`, `idx_user(user_id)`, `idx_status_created(status, created_at)` |
| `orders.user_id` NDV | 5,000 |
| `order_items` | ~797,819 rows |
| Existing `order_items` indexes | `PRIMARY(id)`, `idx_order(order_id)` |
| `order_items.sku_id` NDV | 2,000 |
| `order_items.price` NDV | 50 |
| `order_items.qty` NDV | 5 |

### 3.3 Observed Native Plan

Both UNION branches scanned `order_items` first (table scan), then looked up `orders` via `idx_user`:

| Branch | `order_items` Access | Rows Scanned | Estimated Filtered Rows | `orders` Access | Rows per Lookup |
|---|---|---:|---:|---|---:|
| Branch 1 | ALL (Table Scan) | 797,819 | ~88,628 | `ref` on `idx_user` | 59 |
| Branch 2 | ALL (Table Scan) | 797,819 | ~26,591 | `ref` on `idx_user` | 59 |

These estimates indicate approximately 6.8 million matching `orders` record visits
across the branches prior to residual filtering, demonstrating why repeated parameterized
access cost dominates the query.

## 4. Root Causes and Boundaries

### 4.1 Distinct Ratio Confused with Predicate Selectivity

```text
Distinct ratio = NDV / table_rows = 2,000 / 797,819 = 0.250683%
Uniform equality selectivity = 1 / NDV = 0.05%
Uniform matching rows per present key = table_rows / NDV ≈ 399 rows
```

A low distinct ratio (`< 5%`) does not imply poor indexing benefit. For equality
predicates, selectivity is inversely proportional to NDV (`1 / NDV`), which is 0.05%
here—a significant filter. In JOIN lookups, effectiveness depends on outer row counts,
key skew, cache behavior, covering access, and row fetches, not merely table-level NDV.

### 4.2 JOIN Opportunity Confused with Physical Plan Roles

`JoinRule` correctly inspects both sides of a JOIN because indexing an outer table
can allow the optimizer to reverse the join order. However, diagnostics previously
emitted messages declaring the target table as "driven" without plan evidence.
Physical operator roles belong to specific query blocks and execution plans, not global
table identities. Mislabeled nested-loop roles also confused hash join build/probe sides.

### 4.3 Post-Hoc Causal Rejection Explanations

The rejection helper previously checked if a candidate was unused, then inspected
`MinColumnSelectivity = 0.05`. Even when configured off, default fallbacks revived
the threshold and labeled the candidate as rejected due to "low cardinality."
Invalid evaluations or unsearched candidates were mistakenly presented as proof that
an index yielded no benefit.

### 4.4 Per-Candidate Representative Overwriting

`recordGlobalCandidateSearchEvaluations` historically stored only one scalar evaluation
record per candidate. In a sequence:
1. Baseline + Candidate A: cost improves from 1000 to 600 (A is used).
2. Baseline + Candidate A + Candidate B: cost improves to 400 (only B is used).
3. Candidate A's representative was overwritten by the combination result where A was unused.

Consequently, A was misdiagnosed as ineffective, hiding the fact that A provided
independent benefit and was merely superseded by a superior design.

## 5. Source Navigation

Primary implementation entry points in `sql-gunyu`:

| Area | Package / Path | Key Symbols |
|---|---|---|
| Candidate Patterns | `pkg/mysql/cost/` | `index_patterns.go`: `EnumerateIndexPatterns`, `IndexPattern` |
| Candidate Sources | `pkg/mysql/optimizer/` | `candidate_sources.go`, `index_patterns.go`: `buildIndexCandidateSources` |
| Candidate Admission | `pkg/mysql/optimizer/` | `rule_index_optimize.go`: `isColumnToColumnComparison` |
| Combinations & Search | `pkg/mysql/optimizer/` | `global_search.go`: `searchBestGlobalDesign`, `greedyGlobalDesignSearch` |
| Scenario Attribution | `pkg/mysql/optimizer/` | `candidate_scenarios.go`: `recordGlobalCandidateSearchEvaluations` |
| Rejection Diagnostics | `pkg/mysql/optimizer/` | `report_candidate_reasons.go`: `buildWhatIfRejectedSuggestions` |
| Access Path & Predicates | `pkg/mysql/cost/` | `access_path.go`, `conjunct_match.go`, `work_access.go` |
| Predicate Pushdown & DNF | `pkg/mysql/explain/` | `dnf.go`, `virtual_pushdown.go` |
| Whole-Query Cost | `pkg/mysql/cost/` | `whole_query_cost.go`: `WholeQueryCost`, `inner_hash_work.go` |
| Result Model & Contracts | `pkg/mysql/optimizer/` | `result_model.go`, `report_public_projection.go`, `candidate_scenarios.go` |
| Localization | `pkg/mysql/optimizer/` | `messages.go`, `locales/mysql/zh.toml` |
| Planbench & Qualification | `tests/mysql/mysqlplanbench/` | `qualification_fixture_test.go`, `qualification_integration_test.go` |

## 6. Target Architecture: Four Decoupled Layers

```text
┌─────────────────────────────────────────────────────────────┐
│ 1. Candidate Generation (Pattern Encoders & Adapters)      │
│    - Bounded shape generation (JOIN-first, filter, payload) │
│    - Legal candidates admitted without NDV veto             │
└──────────────────────────────┬──────────────────────────────┘
                               │
┌──────────────────────────────▼──────────────────────────────┐
│ 2. Semantic Access-Path Analysis (Logical IR / Bound AST)   │
│    - Exact DNF predicate matching & overflow preservation   │
│    - Endpoint exclusivity & single BETWEEN expression count │
│    - Residual & JOIN dependency covering collection         │
└──────────────────────────────┬──────────────────────────────┘
                               │
┌──────────────────────────────▼──────────────────────────────┐
│ 3. Whole-Query Work Evaluation (Dual-Objective Cost Model)  │
│    - Display calibration vs whole-query work accounting     │
│    - Producer startup, derived materialization, UNION temp  │
│    - In-memory inner hash join work equation                │
└──────────────────────────────┬──────────────────────────────┘
                               │
┌──────────────────────────────▼──────────────────────────────┐
│ 4. Evidence-Based Reporting (Multi-Scenario Attribution)    │
│    - Baseline, independent, best-used, & selected scenarios │
│    - Merged source provenance across diagnostic issues      │
│    - Explicit status codes (RECOMMENDED, SUPERSEDED, etc.)  │
└─────────────────────────────────────────────────────────────┘
```

### 6.1 Candidate Generation
- Emits legal physical index shapes from query syntax, column roles, and schema constraints.
- Retains single-column, narrow composite, filter-first, join-first, and covering payload variants.
- Excludes exact duplicate existing indexes, but does not prune candidates solely because
  an existing index shares a prefix.
- Deduplicates identical physical actions while preserving merged provenance across issues.

### 6.2 Semantic Access-Path Analysis
- Matches the complete bound predicate tree against available existing and hypothetical indexes.
- Accounts for equality prefixes, range boundaries, residual filters, covering status,
  and row-fetch requirements.
- Uses identical matching semantics for existing and hypothetical indexes.
- Distinguishes structurally illegal paths from unsupported features and cost-based losses.

### 6.3 Whole-Query Cost Evaluation
- Compares complete queries under identical statistics snapshots and cost configurations.
- Models derived materialization, UNION DISTINCT deduplication, scalar aggregation,
  and join operations.
- Separates independent benefit ($C^*(D_0) - C^*(D_0 + I)$) from marginal combination benefit.
- Maintains hard attempt budgets, memoization, and cancellation safeguards.

### 6.4 Evidence-Based Reporting
- Emits structured `CandidateScenario` records capturing atomic actions, used indexes,
  model revisions, and compact plan digests.
- Classifies candidate outcomes into unambiguous states: `RECOMMENDED`,
  `BENEFICIAL_BELOW_POLICY`, `SUPERSEDED`, `CANDIDATE_NOT_SELECTED`,
  `EVALUATION_FAILED`, and `SEARCH_INCOMPLETE`.
- Preserves backward compatibility through legacy evaluation views while projecting
  richer multi-scenario evidence.

## 7. Candidate Matrix for the Motivating Query

For the motivating UNION/JOIN query, candidate generation produces competing designs
evaluated by the cost model:

| Candidate Index | Intended Opportunity |
|---|---|
| `order_items(sku_id)` | Parameterized lookup when `orders` is outer driving table |
| `order_items(sku_id, price, qty)` | JOIN equality, price range, and covering residual qty |
| `order_items(sku_id, qty, price)` | Branch 2 equality/equality/range covering lookup |
| `order_items(price, sku_id)` | Branch 1 range-first covering access |
| `order_items(qty, price, sku_id)` | Branch 2 filter-first covering access |
| `orders(user_id)` | Existing index; parameterized lookup when `order_items` is outer |
| `orders(user_id, amount, note)` | Covering candidate for orders-side residual filters |

Key parts following a range or unconstrained column do not narrow range intervals.
The search evaluates both individual candidates and complementary combinations.

## 8. Non-Goals and Architectural Boundaries

1. **No Database Optimizer Rewrite**: `sql-gunyu` estimates relative candidate benefits
   within a consistent model; it does not replace MySQL's internal query optimizer.
2. **No DDL Execution**: Recommendations provide DDL syntax for users; they are never
   executed by the tool.
3. **No Wall-Clock Runtime Claims**: Modeled cost reductions indicate plan improvements,
   not guaranteed wall-clock time ratios.
4. **No Unbounded Combinatorial Search**: Search strictly limits candidate shapes,
   combination sizes, and backend evaluation attempts.
