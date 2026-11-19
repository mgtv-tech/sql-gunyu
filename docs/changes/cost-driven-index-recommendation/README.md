---
title: Cost-Driven Index Recommendation - Consolidated Documentation
status: Implemented offline; 12/13 qualification comparisons pass; NOT production qualified
last_verified: 2026-10-29
---

# Cost-Driven Index Recommendation

## Executive Summary

This documentation package specifies the architecture, implementation, and
qualification of the **Cost-Driven Index Recommendation** subsystem in `sql-gunyu`.

The initiative transitions MySQL index recommendations from static distinct-ratio
vetoes (`MinColumnSelectivity`) and isolated local access heuristics to:
1. **Evidence-driven candidate admission**: Legal candidates are admitted for
   cost comparison regardless of column distinct ratio (`NDV / rows`).
2. **Bounded candidate generation and combination search**: Generating bounded
   JOIN-first, filter-first, narrow, and payload shapes, combining compatible
   actions across diagnostic issues, and searching via independent passes,
   deterministic pair seeds, and greedy extensions under strict attempt budgets.
3. **Rigorous semantic access-path analysis**: Correcting partial OR pushdown,
   preserving DNF overflow, resolving range endpoint exclusivity, counting
   BETWEEN expressions once, and capturing residual/JOIN covering dependencies.
4. **Whole-query work accounting (`whole-query-work-v4`)**: A dedicated
   recommendation objective modeling producer startup, materialization, UNION
   DISTINCT deduplication, scalar aggregation, in-memory inner hash joins, and
   single-table ordered LIMIT and full-input filesort. Revision v4 adds
   parent-aware access selection for single-table MySQL 8 InnoDB queries
   grouped by one numeric column with a direct COUNT of a non-NULL constant.
   It compares contiguous-key grouping with in-memory temporary grouping under
   full consumption, including a single index interval on the grouping key
   after fixed leading key parts, and builds only the selected plan. The
   group-state work is an uncalibrated estimate and does not account for
   spill. Revision v4 also compares ordered access paths for bounded, positive
   correlated EXISTS chains with complete equality lookup prefixes. Each child
   receives the bindings of its immediate parent. The model bounds the hit rate by the
   fraction of parent keys the inner relation can cover and charges child
   probes only for eligible rows. For an unfiltered parent, complete integer
   singleton histograms give the fraction of parent rows in the shared key
   domain. Repeated bindings or too few expected matches require consuming
   the full input. Missing frequency evidence leaves the ordinary plan
   available. If unknown ordering on an existing index can change the winner,
   the comparison is unevaluable.
   Nonzero hit estimates still assume how matching keys are distributed
   along the driving order. Runtime and skew remain uncalibrated.
   Existing and hypothetical indexes use the same sampled tuples to estimate
   distinct values for a shared full-width prefix. A sampled row contributes
   only when it contains every column in that prefix. With no usable sample,
   an index can still have independent catalog or non-null uniqueness evidence.
5. **Attributable multi-scenario result contracts**: Exposing independent,
   best-used, and selected scenarios with explicit decision codes (`RECOMMENDED`,
   `BENEFICIAL_BELOW_POLICY`, `SUPERSEDED`, `CANDIDATE_NOT_SELECTED`,
   `EVALUATION_FAILED`, `SEARCH_INCOMPLETE`) and merged source provenance.

## Current Qualification Status

**Status: Implemented offline; 12/13 qualification cases pass; NOT PRODUCTION QUALIFIED.**

The live results below predate the ordered LIMIT accounting in v4.

- **Offline validation**: Full test suites in `pkg/mysql/cost`, `pkg/mysql/explain`,
  `pkg/mysql/optimizer`, and `pkg/analysis` pass, including concurrent race checks.
- **Live MySQL 8.0.36 qualification**: On a disposable container with synthetic data,
  12 out of 13 branch-aware candidate-index-use comparisons pass.
- **Open gate**: One comparison (`union_price`) fails native plan agreement (the internal
  model selects a price-driven nested loop in branch B, whereas native MySQL 8.0.36
  chooses table scans and a hash join).
- **Calibration & replay boundaries**: Hash join, parameterized lookup, and operator
  cost terms remain uncalibrated against wall-clock runtimes. 14 historical replay
  failures in `tests/mysql/mysqlplanbench` remain open.
- **Safety rule**: Hypothetical index cost reduction is **not** proof of database plan
  adoption or runtime speedup. Recommended DDL must never be executed automatically.

## Governing Decisions

1. **Four Decoupled Responsibilities**: Candidate generation, semantic access-path
   analysis, whole-query cost evaluation, and result projection have separate concerns.
   No layer may bypass another with string-matching shortcuts.
2. **Logical IR as Authority**: Logical IR and bound AST remain the semantic and evidence
   authority. Adapters reuse existing virtual table models without compromising semantics.
3. **Cost-Driven Admission**: Column distinctness (`NDV / table_rows`) does not veto legal
   candidates. Low NDV is purely statistical input to selectivity and ordering.
4. **Truthful, Attributable Outcomes**: Differentiate invalid evaluations, unsearched
   candidates, valid unused candidates, independently beneficial candidates, superseded
   candidates, and recommended designs. Never label combination benefit as individual benefit.
5. **Query Pattern Drives Shape**: Index key columns and ordering follow bound query roles
   (equijoins, range conjuncts, ordering, payloads), not current literal values.
6. **Dual Cost Objectives**: Separate `DefaultGlobalOptimizeOptions()` (calibrated native
   display cost) from `RecommendationOptimizeOptions()` (`whole-query-work-v4` whole-query
   work accounting).

## Documentation Map

The documentation is organized into three functional reference documents:

```text
docs/changes/cost-driven-index-recommendation/
├── README.md            <- Executive summary, current status, governing principles (this file)
├── DESIGN.md            <- Problem background, motivating query, architecture, candidate matrix
├── IMPLEMENTATION.md    <- Detailed subsystem implementation across candidate, access, cost, and report layers
└── VALIDATION.md        <- Live MySQL qualification matrix, replay harness, benchmarks, and open gates
```

### 1. [DESIGN.md](DESIGN.md) — Architecture & Target Design
- Incident background and motivating UNION/JOIN query shape
- Observed schema, statistics, native execution plans, and initial report defects
- Root cause analysis: distinct-ratio confusion, driving/driven role misattribution, per-candidate overwrite
- Four-layer decoupled architecture and candidate matrix for the motivating query

### 2. [IMPLEMENTATION.md](IMPLEMENTATION.md) — Subsystem Implementation
- **Candidate Generation & Search**: NDV veto removal, bounded pattern generation (`index_patterns.go`),
  action compatibility, independent/pair/greedy search passes, attempt budgets, source provenance
- **Semantic Access & Predicates**: Partial OR pushdown, DNF overflow preservation, range endpoint
  intersection, BETWEEN/LIKE handling, residual covering dependencies, branch cache identity
- **Whole-Query Cost Model**: Dual objectives, derived relation materialization, UNION DISTINCT work,
  scalar aggregation work, inner hash work formula, sample-based access costing, row bounds
- **Public Result Model & Contracts**: Multi-scenario schema (`CandidateScenario`), decision codes,
  merged sources, compatibility projection, localization, release tools

### 3. [VALIDATION.md](VALIDATION.md) — Qualification & Verification Evidence
- Controlled qualification methodology and database safety contracts
- Synthetic test fixture: tables, distributions, and skew
- 13-case live qualification matrix on MySQL 8.0.36 with branch-aware index matching
- In-depth analysis of the open gate (`union_price` nested loop vs hash join)
- Public Agent pipeline validation on 20,000 / 60,000 row datasets
- Deterministic offline replay architecture (`observations.json`)
- Microbenchmarks, race condition verifications, and release qualification checklist

## Quick Reference

| Concept | Value / Setting | Description |
|---|---|---|
| Model Revision | `whole-query-work-v4` | Current recommendation work-accounting revision |
| Display Objective | `DefaultGlobalOptimizeOptions()` | Unchanged native EXPLAIN query_cost calibration |
| Work Objective | `RecommendationOptimizeOptions()` | Whole-query work accounting used for recommendations |
| Deprecated Config | `MinColumnSelectivity` | Kept parseable for compatibility; has no admission effect |
| Max Global Designs | `12` | Hard design-memo cache bound per search |
| Pattern Column Limit | `MaxIndexColumns` (default 5) | Maximum columns per generated candidate index |
| Pattern Shape Budget | $\le 16$ per conjunct | Bounded enumeration using $\le 3$ range leaders |
