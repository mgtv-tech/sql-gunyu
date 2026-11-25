# MySQL Whole-Query Optimizer & Cost-Driven Index Recommendation Implementation Reference (IMPLEMENTATION)

This document serves as the technical implementation reference for the **MySQL Whole-Query Optimizer and Cost-Driven Index Recommendation Refactor**, detailing core operator evolution, architectural hardening, the comprehensive code review audit ledger (P0–P2 issues remediated), and multi-version qualification gates.

---

## 1. Architectural Goals & Engineering Boundaries

This refactoring focuses on `pkg/mysql/cost/` and `pkg/mysql/optimizer/`. The primary objective is to enable the optimizer to evaluate and compare full table scans against order-first Top-N streaming scans (`LIMIT + OFFSET`) under a consistent physical design, eliminating rigid query-shape specializations while guaranteeing concurrency safety and determinism across versions.

- **Semantic Safety Invariant**: Strictly adheres to SQL semantic invariance. No physical plan choice or index recommendation may alter query output row count, `NULL` semantics, de-duplication behavior, ordering, or predicate filtering scope.
- **Unified Cost Metric**: Employs an internal whole-query work unit (`INTERNAL_COST_UNIT`), aligning benefit accounting across single-table, multi-table JOIN, subqueries, and sorting/aggregation.
- **Publication Defensive Gates**: When statistical support is incomplete, conditional fanout evidence is missing, or cost intervals overlap, recommendations are strictly downgraded to qualitative advice (`ADVISORY_ONLY`), preventing the emission of risky DDL.

---

## 2. Core Operators & Cost Model Evolution

### 2.1 Nested EXISTS & Correlated Subquery Probing (`pkg/mysql/cost/`)
- **Multi-Level Ordered Probe Chain & Scoped Observed Evidence (`ordered_probe_profile.go`, `observed_nested_probe.go`, `scoped_observed_evidence.go`, `observed_materialization.go`)**:
  Abstracts variable-length ($\ge 2$ levels) linear correlation chains, supporting composite keys (`OuterKey` / `MiddleKey` / `OrderKey`) and row goals (`LIMIT + OFFSET`). `ScopedObservedEvidence` encapsulates validated `OrderedProbeProfile` data behind four explicit verification scopes (`LogicalHits`, `OrderedOuterPrefix`, `MeasuredInnerWork`, and `MaterializeBuildCounts`) so physical lookup counts cannot leak across incompatible candidate indexes while preserving cross-strategy reuse of logical census counts. Physical build-count calibration remains bounded to validated 2–3 level chains (`len(nest) == 3 && driverIdx == 1`); deeper chains ($\ge 4$ levels) or mismatched physical designs safely fall back to model estimation.
- **Constant Propagation & Fanout Estimation**:
  When probe-level correlation conditions are bound to constants by parent equality predicates, marginal hit rates are estimated using histograms or valid UTF-8 page samples (`utf8mb4_bin` / `utf8mb4_0900_bin`). When multiple correlation columns vary simultaneously without joint statistics, the planner falls back to safe candidate paths.
- **Semantic Normalization & Idempotent De-duplication (`exists_limit.go`, `exists_dedup.go`, `exists_projection.go`)**:
  Refactors `EXISTS` predicate idempotent de-duplication to prevent treating inverse inequalities (e.g., `a < b` and `b < a`) as equivalent. Adds defensive bounds checking on query blocks without base tables (derived tables, CTEs).

### 2.2 Order Property Preservation & Top-N LIMIT Early-Stopping
- **Order Preservation Proofs (`order_group.go`, `parent_access.go`, `post_where_finalize.go`)**:
  Sort elimination is granted only when an index prefix strictly covers the requested ordering columns, or when preceding non-matching keys are bound to constants by equality predicates. Skipping constant prefix keys without verifying collation or direction is strictly prohibited. `post_where_finalize.go` detaches and reprices post-WHERE root operators (`GROUP BY`, `HAVING`, `WINDOW`, `DISTINCT`, `ORDER BY`, `LIMIT`) cleanly when attaching subqueries so root ordering and early-stopping stay consistent.
- **Top-N Streaming Scan Early-Stopping Discount**:
  For `ORDER BY ... LIMIT`, if the access path provides the complete requested ordering, the model discounts examined rows based on post-index predicate selectivity while retaining startup costs.
- **Filesort Heap & Merge-Spill Accounting**:
  When index ordering cannot be leveraged, whole-query recommendation mode (`WholeQueryCost`) models filesort work via $\Theta(N \log N)$ key comparisons (`KeyCompareCost`), row evaluation (`RowEvaluateCost`), and external merge-sort spill I/O when `rows * AvgRowLength > sort_buffer_size`, while classic EXPLAIN replay keeps `estimateSortCost80(rows)` for native calibration parity. When `SQL_CALC_FOUND_ROWS` is present, early stopping is bypassed and full scan/sort costs are charged.
- **Outer-Join Order Preservation**:
  `LEFT JOIN` and `RIGHT JOIN` plans retain ordered preserved-side base-table candidates in a Pareto frontier (`Properties.Ordering`); Nested-Loop outer joins (`algorithm == "NESTED_LOOP"`) propagate preserved driver ordering to eliminate `PlanSort` and enable `LIMIT` early stopping, while `HASH_JOIN` / `BKA` clear ordering.

### 2.3 Unified Semijoin IR & Operator Enumeration (`semijoin_ir.go`, `semijoin_operators.go`, `semijoin_predicates.go`, `semijoin_loose_scan.go`, `weedout_cost.go`)
- **Semijoin IR & Semantic Guards (`semijoin_ir.go`, `semijoin_predicates.go`, `exists_strategy_eligibility.go`)**:
  Unifies earlier specialized `flattened_semijoin` / `nested_exists_driver` / `correlated_exists_range` paths into a single semijoin IR tracking `SemiJoinOrigin` (MySQL 5.6+ `IN` vs. 8.0.16+ `EXISTS`), `SemiJoinPolarity` (positive vs. anti-join), and `OuterRowIdentity` (preserving multi-table outer join multiplicity under reverse DuplicateWeedout).
- **Unified LooseScan & Marginal Benefit Guards (`semijoin_loose_scan.go`)**:
  `buildUnifiedLooseScan` evaluates both single-level correlated LooseScan and multi-level ($k \ge 3$) flattened-chain LooseScan, checking leading-key uniqueness, ordered index method (`!Unordered`), full-width prefix coverage, and outer loop iteration order with explicit marginal cost accounting.
- **ReverseWitnessWeedout & Clustered Lookup Parity (`semijoin_operators.go`, `weedout_cost.go`)**:
  Enumerates leaf-driven `ReverseWitnessWeedout` and intermediate-driven `ReverseWitnessWeedout + FirstMatch` candidates across $k$-level chains (within `maxJoinTables`). Temporary table de-duplication costs scale monotonically with input row volume, and clustered PK `eq_ref` lookups price reads via buffer-pool-aware `refReadCost` in `WholeQueryCost` mode (matching `parameterizedIndexLookup`).
- **FirstMatch Short-Circuiting & Conditional Fanout Validation**:
  `buildBoundExistenceProbe` scales local ref lookup cost and examined rows by the FirstMatch stopping fraction $\min(1, \text{attempts}/\text{mean})$ so leaf and nested FirstMatch probes do not charge full unconditioned ref scans. When a FirstMatch driver with deferred ancestor bindings (`queryBlockHasExternalBinding`) lacks statistical evidence for the distribution of actual probe keys, the engine reports `FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING`, blocking uncalibrated quantitative publication.

### 2.4 Grouping, Aggregation & De-duplication (`group_domain.go`)
- **Streaming Index Grouping**: Supports composite key prefix grouping, distinguishing Loose Index Scan from Tight Index Scan.
- **Fallback Filesort Accounting**: When index grouping cannot be used, temporary table materialization and subsequent sorting are charged based on pre-grouped input row volume.

---

## 3. System Architecture & Critical Engineering Hardening

### 3.1 Concurrency Safety & Immutability Contracts (`LogicalQuery`)
- **Read-Only AST Sharing**: Under concurrent analysis, calling mutating methods (such as in-place AST rewrites or visitor passes) on a shared `*LogicalQuery` is prohibited. Thread-local contexts or immutable copies are enforced.
- **Copy-On-Write for Optimization State**: Shared catalogs, hypothetical indexes, and query block contexts use copy-on-write semantics, preventing in-place mutations during concurrent evaluation.

### 3.2 Cross-Run Determinism Guarantees
- **Eliminating Random Map Iterations**: Map traversals affecting plan cache key generation, optimizer switch parsing (`optimizer_switch`), hypothetical index ranking, and sample key selection use sorted slice iterations so diagnostics and DDL outputs remain deterministic across runs.

### 3.3 Two-Tier Metadata, Sampling & Session Cache Lifecycle (`pkg/mysql/db/`)
- **Modular Layered Cache & Singleflight Isolation (`table_cache.go`, `table_cache_clone.go`, `table_cache_flight.go`, `table_cache_size.go`)**:
  Splits `TableInfoLayeredCache` into deep-cloning, in-flight singleflight deduplication, and memory-weight accounting helpers. Generation CAS guards prevent post-DDL resurrection, `SetTableInfo` advances generations and evicts in-flight loads, leader panic/cancellation unblocks followers cleanly, and large writes avoid blocking unrelated small-table reads.
- **Request-Scoped Analysis & Sample Match Caches (`analysis_stats_cache.go`, `sample_match_cache.go`, `session_snapshot.go`, `semijoin_switches.go`)**:
  Caches per-analysis table snapshots and bounded sample-match evaluations (`DefaultSampleMatchCacheMaxEntries`) while validating cache generation and mutable table mutations. Zero-row sampling outcomes are cached consistently across cold upgrades, sparse BIGINT tables, and `OFFSET` degradation, falling back cleanly to column/catalog statistics for virtual index estimation.
- **Bounded Sampling Windows & Geometry Restoration**:
  Default sampling is capped at 20 windows across versions (up to 1,000 rows per window, bounded by `DefaultMaxSampledRows = 20000`), and `fullWidth` / InnoDB page geometry are restored upon cache snapshot reuse.

### 3.4 Hypothetical Index & Whole-Query Plan Caching (`SharedOptimizationCache`)
- **Serialization Completeness**: Serialized plan caches retain `IndexRef.Relation` and typed `persistedDetailValue` metadata in `persistedPlanNode.Details`, preventing loss of relation references or slice/map aliasing upon deserialization.
- **Fingerprint Sensitivity**: Cache fingerprints incorporate `BufferPoolSize`, `PageConfig`, character set/histogram collation, and normalized optimizer switches, invalidating obsolete entries when environmental parameters change.

### 3.5 Analysis Latency Isolation & Soak Verification
- **Decoupled Online Collection & Cost Evaluation (`pkg/mysql/optimizer/prepared_analysis.go`, `pkg/mysql/analysis_bundle.go`, `pkg/mysql/internal/reqtrace/trace.go`)**:
  Separates offline checks, online session/metadata collection, and whole-query cost computation so database connections are not held during CPU-bound planning, verified by latency quantification and fault-storm regressions (`pkg/mysql/analysis_latency_quantify_test.go`, `pkg/mysql/analysis_latency_regression_test.go`).
- **Opt-In MySQL Soak Harness (`tests/soak/mysql/`, `tests/soak/internal/soakkit/`, `soak_inspect.go`)**:
  Provides a `//go:build soak` harness that exercises long-running read-only analysis workloads, tracking memory, cache footprint, latency, and semantic stability without executing caller-supplied SQL.

---

## 4. Code Review & Defect Remediation Audit Ledger

During the refactoring, multiple code review passes audited the working tree against `AGENTS.md` and `docs/testing.md`. The ledger below reconciles the **initial Phase 0–5 remediation (P0-1 ~ P2-4)**, the **8 pre-merge blockers (P0-1 ~ P0-8)**, the **remediated prior P1/P2 wave**, and the **2026-11-24 review snapshot & subsequent 2026-11-25 follow-ups** in [REVIEW.md](REVIEW.md).

### 4.1 Historical Defect Remediation Status (Phase 0–5)

| Issue ID | Severity | Status | Problem Summary | Affected Files (Current Equivalent) | Core Remediation Status |
|---|:---:|:---:|---|---|---|
| **P0-1** | `P0` | **Remediated** | `EXISTS` idempotent de-duplication deleted inverse inequalities; out-of-bounds panic on CTEs | `exists_limit.go`<br/>`exists_dedup.go` | Normalized predicate canonicalization with left/right operand parity; added query-block boundary guards for derived tables and CTEs. |
| **P0-2** | `P0` | **Remediated** | Post-`ORDER BY` and `LIMIT` early-stopping hardcoded to "single subquery + 2-level EXISTS" | `subquery_optimizer.go`<br/>`semijoin_operators.go`<br/>`query_optimizer.go`<br/>`parameterized_existence.go` | Removed `len(query.Subqueries) == 0` restriction in `workOrderedQuery`; generalized `compareParameterizedExistence` to multi-table and queries with or without `ORDER BY`/`LIMIT`. |
| **P0-3** | `P0` | **Remediated** | Global multi-action search lacked marginal benefit threshold; redundant large-table index freeloaded into executable DDL | `global_search.go`<br/>`index.go` | Added `MarginalBenefitRatio` gate for combination search; unified leaf page and catalog page estimation scales. |
| **P0-4** | `P0` | **Remediated** | Disconnect between operators and publication gates; missing conditional evidence published as `QUANTIFIED` | `semijoin_operators.go`<br/>`recommendation.go`<br/>`report_public_advice.go`<br/>`result_model.go` | Corrected unit mismatch in `conservativeReductionCrossesThreshold` using `improvementPercent`; exported 5 gate fields in `ModelPlanEstimate` with JSON tags; added single-action proposal downgrade in `ProjectProposalBenefits`. |
| **P0-5** | `P0` | **Remediated** | Data race on shared `*LogicalQuery`; random `map` iterations broke cross-run determinism | `subquery_optimizer.go`<br/>`sampler.go`, `info.go` | Eliminated in-place AST mutation during concurrent optimization; enforced sorted slice iteration for cache keys, switches, and sampling. |
| **P1-1** | `P1` | **Remediated** | Outer-driven nested parameterized probe locked into "single table + ORDER BY LIMIT" | `parameterized_existence.go`<br/>`index_patterns.go` | Relaxed entry guards in `parameterized_existence.go`; `index_patterns.go` covers both leaf and intermediate `EXISTS` blocks via `correlatedExistsBlockContext`. |
| **P1-2** | `P1` | **Partially Remediated** | `OrderedProbeProfile` hardcoded in `db` layer, rejected valid M:1 links, leaked business warnings | `ordered_probe_profile.go`<br/>`scoped_observed_evidence.go`<br/>`observed_nested_probe.go` | Relocated to `cost` layer with composite multi-key and variable slice support and 4-scope `ScopedObservedEvidence`; relaxed M:1 uniqueness. **Residual boundary**: Physical build-count calibration remains bounded to 2–3 levels (`scoped_observed_evidence.go` requires `len(nest) == 3 && driverIdx == 1`); 4+ levels safely fall back to model estimation. |
| **P1-3** | `P1` | **Remediated** | `SELECT DISTINCT` incorrectly disabled index lookups; ignored columns polluted covering index proofs | `exists_limit.go`<br/>`existence_lookup.go` | Correctly cleared `Distinct` modifier flag; pruned ignored projection columns to restore strict covering index evaluation; added `GROUP BY`/`ORDER BY` ordinal detection in `exists_projection.go`. |
| **P1-4** | `P1` | **Remediated** | Semijoin pruning and cost bias (non-covering baseline index pruned; composite primary key missed early-stop) | `semijoin_operators.go`<br/>`semijoin_loose_scan.go`<br/>`join_optimizer.go` | Consolidated semijoin candidate enumeration into `semijoin_ir.go` / `semijoin_operators.go`; corrected composite selectivity product and primary key early short-circuit. |
| **P1-5** | `P1` | **Remediated** | `SampleTTL < BaseTTL` bound fresh samples to stale metadata; cold cache upgrades lost page geometry | `table_cache.go`<br/>`cache.go`<br/>`page.go`<br/>`statistics.go` | Implemented table generation CAS in `SetPreserveExpiry` to prevent DDL resurrection; synchronized sample eviction; recomputed page geometry via `pageConfigWithPageSize`. |
| **P1-6** | `P1` | **Remediated** | Constant prefix keys erroneously eliminated filesort; prefix index erroneously equated to full-width index | `order_group.go`<br/>`query_optimizer.go`<br/>`global_cost.go`<br/>`rule_index_new.go`<br/>`report_scenario.go` | Fixed constant prefix order elimination; unified prefix/DESC index differentiation in catalog matching. |
| **P1-7** | `P1` | **Remediated** | Plan cache lost `IndexRef.Relation`; fingerprint omitted BufferPoolSize and collation | `optimization_cache.go`<br/>`statistics.go` | Preserved relation references in serialization; incorporated memory size, collation, and normalized switch casing in fingerprints. |
| **P2-1** | `P2` | **Remediated** | MySQL 8.0 functional index misidentified; sampling query dropped `ctx`; single-value table sampling error | `meta.go`, `sampler.go` | Identified virtual/functional index columns; propagated `context.Context` to sampling queries; fixed single-value bounds. |
| **P2-2** | `P2` | **Remediated** | 11 new `cost` diagnostic warnings leaked raw English into Chinese locale responses | `whatif_diagnostics.go`<br/>`locales/common/zh.toml`<br/>`global_search.go` | Integrated diagnostic mapping keys with `zh.toml` for localized warnings and limitations. |
| **P2-3** | `P2` | **Remediated** | `GetTableInfoForAnalysis` cold path performed duplicate deep copies of `PageSamples` | `analysis_stats_cache.go`<br/>`table_cache.go`<br/>`context.go` | Introduced request-scoped read-only analysis snapshots; aligned cache limit to `DefaultMaxSampledRows = 20000`; fixed concurrent mutation race. |
| **P2-4** | `P2` | **Remediated** | Existing tests over-indexed on 3-table `BIGINT` customer/order/item archetype, lacking structural generalization | `structural_generalization_test.go`<br/>`tests/mysql/indexmatrix/data.go` | Added non-3-table, composite-key, multi-branch, and nearby counterexample regressions; eliminated case-ID (`SQ01`/`SQ02`/`SQ09`) and table-name switch branching in `data.go`. |

### 4.2 Remediated Code Review Blockers (P0-1 ~ P0-8)

All 8 earlier P0 blockers have been remediated in the codebase and verified across unit, component, and replay suites:

| Blocker ID | Severity | Status | Area | Problem Summary & Core Remediation | Affected Files | Verification Status |
|---|:---:|:---:|---|---|---|:---:|
| **P0-1** | `P0` | **Remediated** | Testing & Sampling | Restored MySQL 8.0 0-row sample clean degradation `(nil, nil)` avoiding double re-sampling; synchronized sampling windows (20 windows / 20k rows) and 8 KiB page expectations across suites; reconciled 6 drifting planbench fixtures and registered 74th stage inventory entry. | `sampler_mysql80.go`<br/>`statistics.go`<br/>`statistics_test.go`<br/>`fixture_replay_test.go` | **PASS** (`mysqlfixture`, `dynamic`, `pkg/mysql`, `mysqlplanbench`) |
| **P0-2** | `P0` | **Remediated** | Order Preservation | Refactored `accessPathFromQueryCost` and `joinAccessOrdering` to enforce strict column-level checks: verifies `!Unordered`, actual `Direction`, `IndexPartCoversValue`, and `len(pruning.Selected) <= 1`. Prohibits reverse scans on mixed ASC/DESC ranges. | `access_path.go`<br/>`join_ordering.go`<br/>`join_optimizer.go` | **PASS** (`join_ordering_regression_test`, `existing_index_order_test`) |
| **P0-3** | `P0` | **Remediated** | CTE Costing | `joinMemoEntry` retains `sharedCTE` materialization wrapper in `optimizeInnerJoinWithCandidates`; preserves CTE producer and write costs across `compareParameterizedExistenceForJoins` and `compareOrderedJoinSubqueryPlans`. | `join_optimizer.go`<br/>`query_optimizer.go` | **PASS** (`join_order_cte_regression_test`) |
| **P0-4** | `P0` | **Remediated** | Safety Gates & Partitions | Restored `orderUnknown` safety gate in `buildSingleTablePlan` and `compareOrderedSubqueryPlans` so uncalibrated order evidence trips `missingIndexOrderEvidence`; enforced `singlePartitionOrUnpartitioned` guard on multi-partition scans. | `query_optimizer.go` | **PASS** (`query_optimizer_test`, `single_table_test`) |
| **P0-5** | `P0` | **Remediated** | Virtual Index Collision | Implemented deterministic disambiguated index naming in `PhysicalDesign.AvailableIndexes` via `disambiguateDesignIndexName` upon colliding with existing non-equivalent index; distinguished full-width ascending from prefix/DESC/HASH structures. | `physical_design.go`<br/>`index.go`<br/>`global_search.go` | **PASS** (`existing_prefix_whatif_test`) |
| **P0-6** | `P0` | **Remediated** | Cache Serialization | Replaced plain `map[string]any` serialization in `persistedPlanNode.Details` with `persistedDetailValue` typed encoding (`int`, `int64`, `[]string`, `[]int`, etc.); added deep copy of `Details` slices and maps in `clonePlanNode`. | `optimization_cache.go`<br/>`subquery_optimizer.go` | **PASS** (`optimization_cache_contract_test`) |
| **P0-7** | `P0` | **Remediated** | Conjunct Matching | Hardened `matchCompositeIndexForConjunct` to require literal/param equality (`cond.Value != nil`), verify prefix truncation and unordered properties, and added full support for `IS NULL` and `<=>` (NULL-safe equal). | `conjunct_match.go`<br/>`cost.go` | **PASS** (`conjunct_and_order_group_regression_test`) |
| **P0-8** | `P0` | **Remediated** | Group/Window Sort | Hardened `indexCanOptimizeOrderGroup` with bounds and constant prefix checks; `buildSingleTablePlan` tracks `distinctBrokeOrder` and `windowResorted` to prevent premature sort elimination after Distinct/Window operators. | `order_group.go`<br/>`query_optimizer.go` | **PASS** (`order_group_test`, `query_optimizer_test`) |

### 4.3 Prior Review Wave Status & 2026-11-24 / 11-25 Follow-Up Tracking

The earlier review wave's P1-1 ~ P1-12 and P2-1 ~ P2-10 items (truncation/threshold separation, proposal downgrade sync, `cacheGen` validation, `PageConfig`/collation fingerprinting, prefix markers in table snapshots, request-level i18n, read-only AST walking, page 0/1 clustering fix, oversized cache eviction, and atomic hit counters) have been remediated in the current working tree (detailed in §4 of [REVIEW.md](REVIEW.md)).

Following the **2026-11-24 audit snapshot** in [REVIEW.md](REVIEW.md), the **2026-11-24 ~ 11-25** wave additionally landed:
- Unified semijoin IR & Phase 3–4 operators (`semijoin_ir.go`, `semijoin_operators.go`, `semijoin_predicates.go`, `semijoin_loose_scan.go`) and 4-scope observed evidence (`scoped_observed_evidence.go`, `observed_materialization.go`).
- Sampling/selectivity & cache parity regressions addressing [REVIEW.md](REVIEW.md) P1-12 and P1-13 (`TestIsNullSelectivityNotClampedTo100PercentOnOverlappingSamples`, `TestNullableHistogramSelectivityMatchesFullTableProbability`, `TestZeroPageSampledVirtualIndexFallsBackToColumnStatsInSharedCache`).
- Modularized `TableInfoLayeredCache`, singleflight fault/panic isolation, `PreparedAnalysis` connection-hold separation, and the opt-in MySQL soak harness (`tests/soak/mysql/`).

**Remaining follow-up items** tracked against [REVIEW.md](REVIEW.md):
- **Cross-DB coverage inventory sync (`TestSourceCoverageInventory`)**: Currently reports `source=1966, handled=1865, missing=102` (plus 1 unknown source) due to newly added MySQL tests awaiting classification in `tests/postgresql/source_coverage/`.
- **Remaining optimizer edge cases from 2026-11-24 review**: Multi-branch `EXISTS` ordering symmetry, residual-predicate `LIMIT` discounting on ordered joins, explicit `PARTITION` keys in dedup/observed matching, cross-type unique equality / 3-valued `NOT`/numeric folding edge cases, and P2 housekeeping items documented in [REVIEW.md](REVIEW.md).

### 4.4 Optimizer Architecture Hardening (Completed)

Following the database query optimizer architecture review, the following correctness, cost-parity, and safety items were implemented and verified:

| Area | Files | Remediation Summary |
|---|---|---|
| **Correlated Subquery Scope Closure** | `pkg/mysql/cost/logical_query.go` | Propagates enclosing ancestor scopes across arbitrary subquery nesting depth; replaces narrow 6-node check with read-only AST traversal across all expression/clause node types (functions, `CASE`, `LIKE`, `HAVING`, `INNER JOIN ON`); propagates escaping grandparent references while respecting inner alias shadowing. |
| **MySQL 8.4 / 5.7 Switches & `IN`/`NOT IN` Guards** | `pkg/mysql/db/semijoin_switches.go`<br/>`pkg/mysql/db/statistics.go`<br/>`pkg/mysql/cost/exists_strategy_eligibility.go`<br/>`pkg/mysql/cost/join_optimizer.go`<br/>`pkg/mysql/cost/outer_join_optimizer.go`<br/>`pkg/mysql/cost/subquery_optimizer.go` | Maps both `hash_join` and `block_nested_loop` to `SemijoinBuffer` cleanly for MySQL 8.0.20+/8.4; gates `PlanHashJoin` on MySQL 8.0.18+ and `hash_join`/`block_nested_loop` switches; applies `applyNotInNullSemantics` to correlated `NOT IN`; competes `IN` materialized `eq_ref` (single-column unique/PK only) with other strategies in `WholeQueryCost`; guards LooseScan against `HASH`/prefix indexes and filtered inner blocks. |
| **DB Safety & 5.6/5.7 Statistics Accuracy** | `pkg/mysql/db/sampler.go`<br/>`pkg/mysql/db/statistics.go`<br/>`pkg/mysql/db/index.go` | Refuses `OFFSET` sampling when `totalRows > DefaultMaxSampledRows` (20,000), degrading safely to catalog metadata instead of $O(20 \cdot N)$ scans; replaces linear page-extrapolation NDV in `calculateColumnStatsFromPages` with Good-Turing/Chao estimation; enforces monotonic `PrefixCardinalities` in `sampledIndexPrefixes`; reads real `innodb_page_size` on cold upgrade for MySQL 5.6/5.7 and partitioned InnoDB tables. |
| **Cost Parity & `LEFT JOIN` Order** | `pkg/mysql/cost/cost.go`, `cost_fast.go`<br/>`pkg/mysql/cost/semijoin_operators.go`, `semijoin_loose_scan.go`<br/>`pkg/mysql/cost/parameterized_existence.go`<br/>`pkg/mysql/cost/join_ordering.go`, `outer_join_optimizer.go` | Unifies clustered PK `eq_ref` I/O pricing via buffer-pool-aware `refReadCost` in `WholeQueryCost`; introduces superlinear $\Theta(N \log N)$ + merge-spill filesort pricing using `AvgRowLength` while preserving classic `estimateSortCost80`; scales FirstMatch probe lookup cost by stopping fraction $\min(1, \text{attempts}/\text{mean})$; enables NLJ `LEFT`/`RIGHT OUTER JOIN` order preservation and `LIMIT` early stopping via Pareto frontier. |
| **Global Search & DDL Naming** | `pkg/mysql/optimizer/result_model.go`<br/>`pkg/mysql/optimizer/global_search.go`<br/>`pkg/mysql/optimizer/global_cost.go` | Separates `CandidateSearchSummary.PlanSearchTruncated` from `Truncated` so single-plan depth caps do not falsely stamp `SEARCH_INCOMPLETE` on completed global searches; enforces MySQL's 64-character identifier limit during candidate index disambiguation and syncs disambiguated names back to `Suggestion.Index` and `CREATE INDEX` DDL. |

---

## 5. Multi-Version Support & Verification Gates

Verification status across offline and historical live gates (detailed in [VALIDATION.md](VALIDATION.md)):
1. **Offline 72-Group / 155-Scenario Matrix & SQ09 Refresh (2026-11-25)**: `TestAgentIndexRecommendationMatrix` for SQ09-B reports internal model cost dropping `147,285.54 -> 195.69` and estimated examined rows dropping `576,158 -> 556` (output `50 -> 50`), recommending `orders(customer_id, tenant_id, status)` with executable DDL; SQ09-A reports `147,784.47 -> 193.49` and `576,158 -> 556`, recommending `order_items(sku_id, order_id)` + `orders(customer_id, tenant_id, status)`.
2. **Multi-Version Compatibility Matrix (2026-11-22 live snapshot)**: Verified across Oracle MySQL 5.6.51, 5.7.44, 8.0.18, 8.0.26, 8.0.32, 8.0.36, 8.0.45, and 8.4.3 for syntax, catalog tables, histograms, and optimizer switches.
3. **Live MySQL 8.0.36 Qualification (2026-11-22 live snapshot)**: In isolated Docker containers, SQ09-B live median wall-clock dropped `182.6 ms -> 1.02 ms` and storage engine handler reads dropped `305,002 -> 150`. These live measurements are distinct from internal model work units (`INTERNAL_COST_UNIT`) and were not re-run after the 2026-11-24/25 offline refactoring wave. Full release freeze remains gated on syncing `TestSourceCoverageInventory` and closing remaining tracked items in [REVIEW.md](REVIEW.md).
