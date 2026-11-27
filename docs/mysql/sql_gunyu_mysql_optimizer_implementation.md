# MySQL Optimizer Implementation in sql-gunyu: Diagnostic and Advisory Engine


This document explores the architectural design and implementation of the `sql-gunyu` MySQL optimizer: an external diagnostic and advisory engine that detects anti-patterns, evaluates whole-query execution costs, and recommends composite indexes without mutating live databases.

---

## 1. High-Level Vision: Execution Optimizer vs. Diagnostic Optimizer

| Dimension | Native Engine Optimizer (e.g. MySQL CBO) | Advisory Engine Optimizer (sql-gunyu) |
|---|---|---|
| **Primary Goal** | Finds the best execution plan under existing physical indexes | Finds defects, explains root causes, and designs optimal new indexes |
| **Execution Safety** | Executes queries directly (with CPU and I/O load) | Read-only analysis; never runs caller DML or applies DDL |
| **Output Contract** | Binary physical iterator tree | Structured report (`Issue`, `Suggestion`, `EvaluationReport`) |
| **What-If Evaluation** | Bound to existing physical indexes | Simulates candidate indexes and quantifies relative cost improvements |

---

## 2. Architecture & Pipeline Topology

```text
                           Input: (SQL Text, RequestOptions)
                                          │
                                          ▼
     ┌────────────────────────────────────────────────────────────────────────┐
     │ 1. Parser & Static AST Rules Phase (Zero DB Connection Required)       │
     │    - AST Parsing & Table/Column Visitor Extractions                    │
     │    - Rule Evaluation (e.g. SELECT *, Column Wrap Functions)            │
     └────────────────────────────────────┬───────────────────────────────────┘
                                          │ If DSN is present
                                          ▼
     ┌────────────────────────────────────────────────────────────────────────┐
     │ 2. Native EXPLAIN & Metadata Collection Phase                          │
     │    - EXPLAIN FORMAT=JSON (Without ANALYZE)                             │
     │    - Schema, Index Definitions, & records_per_key Statistics           │
     │    - Bounded In-Memory Sampling (PageSamples)                          │
     └────────────────────────────────────┬───────────────────────────────────┘
                                          │
                                          ▼
     ┌────────────────────────────────────────────────────────────────────────┐
     │ 3. Whole-Query Cost Evaluation & Candidate Search Phase                │
     │    - Predicate Classification (Equality, Range, Join, Sort, Covering) │
     │    - Golden Ordering Heuristics for Composite Indexes                  │
     │    - Cost Modeling & Search Funnel Pruning                             │
     └────────────────────────────────────┬───────────────────────────────────┘
                                          │
                                          ▼
     ┌────────────────────────────────────────────────────────────────────────┐
     │ 4. Diagnostic Coordinator & Projection Phase                           │
     │    - Deduplication & Conflict Resolution                               │
     │    - Causality Merging (Suppresses noisy warnings when root cause found│
     │    - Public Contract Projection & Lossless Localization (i18n)         │
     └────────────────────────────────────────────────────────────────────────┘
```

---

## 3. The Diagnostic Coordinator: Resolving Conflicting Diagnoses

When multiple rules evaluate a query concurrently, naive analyzers produce conflicting reports (e.g., simultaneously reporting "Full Table Scan", "Unindexed JOIN", and "Filesort").

The `DiagnosticCoordinator` implements a four-stage coordination funnel:
1. **Deduplication**: Merges issues with identical type, table, and columns.
2. **Causal Suppression**: Suppresses derivative symptoms (e.g. `FILESORT_USED`) when an upstream root cause (e.g. `INDEX_NOT_USED`) is already identified and addressed by a candidate index.
3. **Severity Calibration**: Dynamically overrides severity based on table row counts and scan thresholds.
4. **Action Linking**: Associates actionable index recommendations directly with their originating diagnostic issues.

---

## 4. Index Design Engine & Column Ordering Heuristics

The engine classifies predicates on candidate tables into five functional roles:
1. **Equality Predicates (`=`, `<=>`)**: Placed at the leftmost prefix of composite indexes to maximize selectivity.
2. **Equi-Join Predicates (`ON a.id = b.a_id`)**: Positioned alongside equality predicates.
3. **Range Predicates (`<`, `>`, `BETWEEN`, `LIKE 'prefix%'`)**: Placed immediately following equality columns (MySQL stops using composite index keys after the first range column).
4. **Ordering & Grouping Columns (`ORDER BY`, `GROUP BY`)**: Appended after range columns to eliminate filesort when possible.
5. **Covering Columns (`SELECT` projections)**: Appended at the tail to enable index-only covering scans.

---

## 5. Whole-Query What-If Search Funnel

To prevent combinatorial explosion across multi-table queries, the search engine applies a tiered funnel:
- **Baseline Alignment**: Computes internal model cost for the native plan baseline to verify calibration.
- **Candidate Pruning**: Evaluates single-index candidates first, eliminating designs that fail to achieve threshold benefit.
- **Pair Search**: Evaluates combinations of promising individual candidates.
- **Reason Tracking**: Documents explicit reasons when candidates are rejected (e.g. redundant with existing index, insufficient benefit, or budget truncation).

---

## 6. Public Contract Projection & Lossless Localization

Internal optimizer representations are decoupled from external consumption:
- Issues and recommendations are mapped to public Go types (`*analysis.AnalyzeResult`).
- All text descriptions carry a `MessageRef` containing a catalog template ID and argument map.
- Reports can be re-rendered into any supported language (e.g. Chinese or English) completely in-memory via `agent.RenderResult()` without re-running analysis.
