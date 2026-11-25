---
title: Whole-Query Optimizer & Cost-Driven Index Recommendation - Qualification & Verification Specification (VALIDATION)
status: Offline matrix PASS (155/155; SQ09 refreshed 2026-11-25); Live focus scenarios & 8-version compatibility gate PASS (2026-11-22 snapshot)
last_verified: 2026-11-25 (offline SQ09 refresh); 2026-11-22 (live & 8-version qualification)
---

# Whole-Query Optimizer & Cost-Driven Index Recommendation: Qualification & Verification Specification (VALIDATION)

This document serves as the comprehensive verification asset for the **MySQL Whole-Query Optimizer and Cost-Driven Index Recommendation Refactor**, covering:
1. **Qualification Methodology, Assertions & Data Contracts** (paired positive/negative designs, F/M/R/C four-tier assertions, shared synthetic catalog, and entry points).
2. **Offline 72-Group / 155-Scenario Matrix Results Ledger** (Baseline Matrix, Multi-Table JOIN, Subqueries/CTEs, Aggregation, and Predicates).
3. **Live MySQL 8.0/8.4 Qualification Protocol (Live Qualification SOP)** (ephemeral schemas `sgy_ixlab_*`, session timeouts, resource limits, and automated teardown).

> [!NOTE] Executive Summary & Test Report
>
> | Dimension | Target / Scope | Result | Key Quality Metrics |
> |---|---|:---:|---|
> | **Offline Test Matrix** | 72 paired groups, 155 test scenarios | **155 / 155 PASS (100%)** | 92 scenarios emit public analysis reports, 69 recommend added index DDL; SQ09 internal-model baseline refreshed on 2026-11-25; zero data races (`-race`). |
> | **Live Qualification (2026-11-22 snapshot)** | MySQL 8.0.36 isolated container (`sgy_ixlab_*`) | **Focus cases PASS** | SQ09 complex nested query achieves `missed=0`; storage engine handler read counts drop from 305,002 to 150 (-99.95%), median wall-clock runtime drops from 182.6 ms to 1.02 ms. Not re-run after 2026-11-24/25 offline refactoring. |
> | **Multi-Version Gate (2026-11-22 snapshot)** | MySQL 5.6.51 through 8.4.3 (8 versions) | **8 / 8 PASS** | Syntax, system catalogs, histograms, and `optimizer_switch` compatibility preserved with zero regressions. Not re-run after 2026-11-24/25 offline refactoring. |
> | **Safety & Determinism** | Memory, Concurrency & Soak Guardrails | **PASS** | Read-only `LogicalQuery` sharing with zero data races; bounded layered metadata/sample caches; opt-in MySQL soak harness (`tests/soak/mysql/`). |
>
> **Explicitly Out-of-Scope**: Recursive CTEs, LATERAL derived tables, JSON/fulltext indexes, spatial indexes, partition pruning, and UPDATE/DELETE locking semantics.

---

## Part 1: Qualification Methodology, Assertions & Data Contracts

### 1.1 Meaning of Positive Cases, Counterexamples, and Assertions

- **A Positive Case**: The preconditions justifying the hypothesis hold true.
- **B Counterexample**: Alters a single precondition to verify that the hypothesis cannot be unconditionally applied, or asserts that the recommendation remains invariant under confounding factors. Counterexamples are valid SQL queries, and do not necessarily imply "no index recommended".
- **Independent Facts (F)**: Ground-truth logical facts derived from deterministic generation rules, set/interval/cardinality counts, and bounded window aggregates. Must not invoke the recommendation engine under test to define expected outcomes.
- **Model Assertions (M)**: Assertions based strictly on statistics, catalog metadata, SQL text, and cost semantics available through production interfaces. Includes candidate adoption, work units, logical output invariance across designs, and relative cost direction.
- **Report Assertions (R)**: Verification of candidate origins, DDL formatting, decision rationales, single/combination evaluation references, and action attribution in public reports.
- **Capability Contracts (C)**: Explicit definitions of what current interfaces can express versus areas designated as unevaluable, preventing fabricated inputs or unsubstantiated precision.

Ground-truth data facts do not automatically become exact estimation assertions. Exact estimates are asserted only when input evidence and model contracts support them. Baseline and candidate plans for the same SQL and profile must maintain identical logical output estimates. When costs are equivalent, stable decision rules must be asserted without arbitrarily forcing a single winner.

### 1.2 Shared Catalog, Synthetic Data, and Visible Evidence

The suite builds upon the deterministic data generator in `tests/mysql/indexmatrix/` under catalog identifier `commerce-index-v1`:

| Table | Base Cardinality | Columns and Primary Constraints |
|---|---:|---|
| `customers` | 10,000 | `id` (PK), `tenant_id`, `region`, `tier`, `email`; region skew, partially correlated tier, high-NDV email. |
| `orders` | 240,000 | `id` (PK), `tenant_id`, `customer_id`, `status`, `created_at`, `priority`, `amount`, `note`; deterministic timestamps, wide notes with NULLs. |
| `order_items` | ~490,000 | `id` (PK), `order_id`, `sku_id`, `quantity`, `price`; bounded high-fanout orders, hot SKUs. |
| `events` | ~100,000 | `id` (PK), `tenant_id`, `user_id`, `event_type`, `occurred_at`, `payload`; nullable user_id, skewed event types, wide payload. |

The catalog defaults to primary keys on `id`. Existing secondary indexes are explicitly enumerated per group. Each scenario utilizes a named profile derived from the base catalog (e.g., `j01-region-rare`, `sq06-limit-100`). Modifying a logical distribution variable requires corresponding updates to its derived histograms, NDV, null counts, and leaf pages.

Visible evidence is strictly restricted to production interfaces: table row counts, page counts, average row width, column NDVs, null counts, marginal histograms, existing index prefix cardinalities, and bounded page samples. Joint frequencies and uncollected correlation distributions are treated as independent facts (F), never leaked to optimizer decision heuristics.

### 1.3 Execution and Verification Protocols

#### Data Contract Validation Precedes Recommendation
Every test execution validates scenario ID uniqueness, paired A/B definitions, catalog integrity, candidate key validity, primary key uniqueness, NULL constraints, and histogram/NDV coherence before invoking optimization passes. Data contract violations halt execution immediately.

#### Component Benchmarking
Uses `cost.RecommendationOptimizeOptions()` over the production `WholeQueryCost` pipeline, evaluating baseline $D_0$, individual candidates $D_0 + K_1$, $D_0 + K_2$, and legal combinations $D_0 + K_1 + K_2$. Asserts cost non-negativity, logical output row consistency, actual operator adoption, probe counts, filesort elimination, and temporary table materialization.

### 1.3.1 Agent End-to-End Acceptance

Reuses in-memory fixtures in `pkg/mysql/agent_acceptance_test.go` and the offline harness in `pkg/mysql/agent_index_matrix_test.go`. Synthetic EXPLAIN plans for complex queries must match query relations, aliases, query blocks, and baseline conditions; applying single-table fixtures to multi-table queries is prohibited. 

Matches candidates and evaluations by physical table, key columns, alias, and query block, without relying on array indices, generated index names, or fixed block numbers. Validates final recommendations, DDL, non-adoption/zero-benefit reasons, and benefit references. DDL must target physical base tables, never CTE/derived aliases; DDL is verified syntactically without execution. 

At least 24 paired groups must be validated through standard Agent pipelines: J01/J02/J04/J05/J07/J08/J09/J10, SQ01/SQ02/SQ03/SQ04/SQ06/SQ08/SQ09/SQ12, G01/G03/G04/G06, P01/P07/P10/P12. Accounting reflects actual pipeline execution; manual candidate benchmarks do not substitute for end-to-end Agent validation. 

### 1.3.2 Unevaluable Cases & Missing Evidence Contracts

Currently `pkg/mysql/cost/whole_query_cost.go` explicitly treats as unevaluable: HAVING, DISTINCT aggregation, wrapped aggregate projections, ORDER BY aggregate expressions, unsupported aggregate functions, and multi-table joins involving derived tables within the same query block. These reasons must be preserved. 

P14–P16 currently lack catalog representations for prefix lengths, physical directions, or index visibility. Their A/B pairs serve as independent facts and expressibility contracts, rather than model cost inputs. Other groups that cannot be quantified report their stage and evidence while retaining executable data/parser/report contract tests. 



### 1.4 Test Infrastructure Entry Points

| File / Package | Role and Verification Scope |
|---|---|
| `tests/mysql/indexmatrix/data.go`, `facts.go`, `cases.go` | Shared catalog, deterministic row generators, independent facts, and matrix registry. |
| `pkg/mysql/optimizer/index_matrix_test.go` | Baseline, single-action, and combination evaluation across whole-query cost paths. |
| `pkg/mysql/agent_index_matrix_test.go` | End-to-end `Agent.Analyze` candidate generation, synthetic I/O, and public report assertion. |
| `pkg/mysql/optimizer/global_cost_topn_test.go` | Top-N regressions, preserving `DATE(created_at)` and `SELECT *` variants. |
| `pkg/mysql/cost/whole_query_cost.go`, `whole_query_work_test.go` | Whole-query execution work contracts, operator work accounting, and early-stopping models. |
| `pkg/mysql/cost/join_ordering_regression_test.go` | Join ordering properties, order preservation proofs, and row count invariance. |

### 1.5 Offline Verification Commands

```bash
# 1. Execute data contracts
go test ./tests/mysql/indexmatrix -run '^TestIndexRecommendationMatrixData$' -count=1

# 2. Run specific scenario by ID
INDEX_CASE=SQ09 go test ./pkg/mysql/optimizer -run '^TestWholeQueryIndexRecommendationMatrix$' -count=1 -v
INDEX_CASE=SQ09 go test ./pkg/mysql -run '^TestAgentIndexRecommendationMatrix$' -count=1 -v

# 3. Full 72-group / 155-scenario matrix execution
go test ./tests/mysql/indexmatrix ./pkg/mysql/optimizer ./pkg/mysql -run 'Test(IndexRecommendationMatrixData|WholeQueryIndexRecommendationMatrix|AgentIndexRecommendationMatrix)$' -count=1

# 4. Concurrency race detection across modified packages
go test -race ./pkg/mysql/cost/... ./pkg/mysql/db/... ./pkg/mysql/optimizer/... -count=1
```

### 1.6 Explicitly Out-of-Scope Capabilities
Recursive CTEs, LATERAL derived relations, JSON/multi-valued indexes, spatial and fulltext indexes, partition pruning, and UPDATE/DELETE locking semantics are strictly excluded from the current matrix scope and fall back to advisory diagnostics.


---

## Part 2: Offline Test Matrix & Results Ledger (72 Groups / 155 Scenarios)

The 72 matrix groups comprise 155 evaluated test scenarios. Among them, 92 scenarios produce public analysis reports, and 69 recommend added indexes. The appendix records regressions for the legacy Demo Top-N suite.

| Category | Groups | Scenarios | Emits Public Report | Recommends Added Index |
|---|---:|---:|---:|---:|
| [Baseline Matrix (Cases 01–20)](#original) | 20 | 43 | 28 | 20 |
| [Multi-Table JOIN (Cases J01–J12)](#join) | 12 | 25 | 24 | 21 |
| [Subqueries, Derived Tables & CTEs (Cases SQ01–SQ14)](#subquery) | 14 | 28 | 18 | 14 |
| [Aggregation, Window Functions & Set Operations (Cases G01–G08)](#aggregate) | 8 | 20 | 10 | 6 |
| [Predicates, Data Types & Index Properties (Cases P01–P18)](#predicate) | 18 | 39 | 12 | 8 |

**Formal Recommendation** represents index actions emitted in public analysis reports with columns in output order. **Lowest Component Cost Benchmark** evaluates total query cost using predefined candidate designs. Costs are expressed in `INTERNAL_COST_UNIT`. Arrows ($\to$) indicate transitions from baseline to candidate design.

<a id="original"></a>

### 2.1 Baseline Matrix (Cases 01–20)

#### 01 Top-N Ordering Keys vs Range Keys

A and B use the identical SQL query.

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' AND priority >= 90 ORDER BY created_at DESC LIMIT 20
```

##### 01-common A Positive Case

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at)`. Cost: 59,000 → 2,014.39, Examined rows: 240,000 → 80, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: High priority selectivity. After binding tenant_id and status, scanning in descending created_at order quickly produces 20 matching rows and eliminates filesort.

##### 01-rare B Counterexample

Profile: `priority-rare`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, priority)`. Cost: 34,020 → 39.3, Examined rows: 240,000 → 19, Output rows: 20 → 20, Candidate retains filesort. 
- **Rationale**: Low priority selectivity. Filtering by priority first and sorting the small intermediate result is cheaper than scanning the time index and skipping large volumes of non-matching rows.

#### 02 Ordering Index vs OFFSET

##### 02-early A Positive Case

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' ORDER BY created_at DESC LIMIT 20
```

Profile: `priority-common`. 

- **Formal Recommendation**: `orders(tenant_id, status, created_at)`. Cost: 134,000 → 2,003.6, Examined rows: 240,000 → 20, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at)`. Cost: 134,000 → 2,003.6, Examined rows: 240,000 → 20, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: Ordered scan terminates as soon as LIMIT 20 rows are reached. An index on filter columns only must feed all matching rows into a filesort.

##### 02-beyond B Counterexample

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' ORDER BY created_at DESC LIMIT 20 OFFSET 100000
```

Profile: `priority-common`. 

- **Formal Recommendation**: `orders(tenant_id, status, created_at)`. Cost: 134,000 → 20,000, Examined rows: 240,000 → 100,000, Output rows: 0 → 0. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at)`. Cost: 134,000 → 20,000, Examined rows: 240,000 → 100,000, Output rows: 0 → 0, Candidate plan eliminates filesort. 
- **Rationale**: When OFFSET reaches or exceeds the result set boundary, the ordered path must still scan the entire equality prefix. The benefit of an ordering suffix comes primarily from eliminating the sort.

##### 02-at-boundary Boundary Case

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' ORDER BY created_at DESC LIMIT 20 OFFSET 99980
```

Profile: `priority-common`. 

- **Formal Recommendation**: `orders(tenant_id, status, created_at)`. Cost: 134,000 → 20,000, Examined rows: 240,000 → 100,000, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at)`. Cost: 134,000 → 20,000, Examined rows: 240,000 → 100,000, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: OFFSET 99,980 plus LIMIT 20 consumes exactly 100,000 rows within the equality prefix. The ordering key avoids filesort.

#### 03 Composite Ordering Direction

##### 03-full A Positive Case

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' ORDER BY created_at DESC, amount DESC LIMIT 20
```

Profile: `priority-common`. 

- **Formal Recommendation**: `orders(tenant_id, status, created_at, amount)`. Cost: 134,000 → 2,003.6, Examined rows: 240,000 → 20, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status, created_at, amount)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at, amount)`. Cost: 134,000 → 2,003.6, Examined rows: 240,000 → 20, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: Both created_at and amount require descending order; a backward scan over a fully ascending composite key satisfies the requirement.

##### 03-mixed B Counterexample

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' ORDER BY created_at DESC, amount ASC LIMIT 20
```

Profile: `priority-common`. 

- **Formal Recommendation**: `orders(tenant_id, status)`. Cost: 134,000 → 120,000, Examined rows: 240,000 → 100,000, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at, amount)`. Cost: 134,000 → 120,000, Examined rows: 240,000 → 100,000, Output rows: 20 → 20, Candidate retains filesort. 
- **Rationale**: created_at is DESC while amount is ASC; a single index scan cannot satisfy mixed directions without explicit sorting. A filter prefix still bounds examined rows.

#### 04 Expression Ordering vs Blocking Sort

##### 04-stream A Positive Case

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' ORDER BY created_at DESC LIMIT 12
```

Profile: `priority-common`. 

- **Formal Recommendation**: `orders(tenant_id, status, created_at)`. Cost: 134,000 → 2,002.16, Examined rows: 240,000 → 12, Output rows: 12 → 12. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at)`. Cost: 134,000 → 2,002.16, Examined rows: 240,000 → 12, Output rows: 12 → 12, Candidate plan eliminates filesort. 
- **Rationale**: With the prefix fixed to a constant, the index order on created_at satisfies the original column ordering, terminating early once 12 rows are retrieved.

##### 04-blocking B Counterexample

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' ORDER BY ABS(created_at) DESC LIMIT 12
```

Profile: `priority-common`. 

- **Formal Recommendation**: `orders(tenant_id, status)`. Cost: 134,000 → 120,000, Examined rows: 240,000 → 100,000, Output rows: 12 → 12. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status)`. Cost: 134,000 → 120,000, Examined rows: 240,000 → 100,000, Output rows: 12 → 12, Candidate retains filesort. 
- **Rationale**: ORDER BY ABS(created_at) requires ordering by expression value. A standard created_at index cannot prove this order, requiring a full sort over all qualifying inputs.

#### 05 Hot/Cold Value Skew vs Recommendation Threshold

##### 05-cold A Positive Case

```sql
SELECT * FROM events WHERE event_type = 'purchase'
```

Profile: `priority-common`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 17,693 → 200.436, Examined rows: 100,000 → 1,000, Output rows: 1,000 → 1,000. 
- **Adoption Location**: `events (Block 1)` accesses via `ref` on `events(event_type)`. 
- **Rationale**: `purchase` accounts for ~1% of rows; indexing event_type isolates matching rows and substantially reduces examined row volume.

##### 05-hot B Counterexample

```sql
SELECT * FROM events WHERE event_type = 'view'
```

Profile: `priority-common`. 

- **Added Index**: None. `events(event_type)` (benefit below recommendation threshold). 
- **Report Candidate Benchmark**: Cost: 17,693 → 17,193, Examined rows: 100,000 → 95,000, Output rows: 95,000 → 95,000. 
- **Rationale**: `view` accounts for ~95% of rows; indexing event_type still examines almost the entire table, providing insufficient cost reduction.

#### 06 Data Volume vs Absolute Benefit

A and B use the identical SQL query.

```sql
SELECT id, event_type FROM events WHERE event_type = 'purchase'
```

##### 06-large A Positive Case

Profile: `priority-common`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 17,693 → 100.5, Examined rows: 100,000 → 1,000, Output rows: 1,000 → 1,000. 
- **Adoption Location**: `events (Block 1)` accesses via `ref` on `events(event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(event_type)`. Cost: 17,693 → 100.5, Examined rows: 100,000 → 1,000, Output rows: 1,000 → 1,000, Candidate plan eliminates filesort. 
- **Rationale**: On a large table, 1% selectivity skips substantial data, and required `id` and `event_type` columns are covered by the secondary index.

##### 06-small B Counterexample

Profile: `small-table`. 

- **Added Index**: None. No candidate admitted into evaluation. 
- **Lowest Component Cost Benchmark**: Adopts `events(event_type)`. Cost: 12 → 0.353, Examined rows: 100 → 1, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: On a small table, 1% selectivity matches only a single row; while relative model benefit exists, Agent admission rules suppress recommending indexes on small tables.

#### 07 Marginal Statistics vs Joint Selectivity

A and B use the identical SQL query.

```sql
SELECT email FROM customers WHERE region = 'NORTH' AND tier = 3
```

##### 07-strong A Positive Case

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `customers(tier, region)`. Cost: 1,023.75 → 75.451, Examined rows: 10,000 → 600, Output rows: 600 → 600, Candidate plan eliminates filesort. 
- **Rationale**: Synthetic data exhibits strong joint selectivity on region and tier. A composite key bounds both columns, but current model multiplies marginal frequencies.

##### 07-weak B Counterexample

Profile: `weak-correlation`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `customers(tier, region)`. Cost: 1,023.75 → 76.897, Examined rows: 10,000 → 600, Output rows: 600 → 600, Candidate plan eliminates filesort. 
- **Rationale**: Weak joint selectivity; the model computes identical marginal frequencies, keeping estimates invariant.

#### 08 Hit Distribution Along Ordered Scans

A and B use the identical SQL query.

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' AND priority >= 90 ORDER BY created_at DESC LIMIT 20
```

##### 08-front A Positive Case

Profile: `priority-front`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at)`. Cost: 59,000 → 2,014.39, Examined rows: 240,000 → 80, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: In ground-truth data, the 20th match occurs at row 20, but the model observes only marginal uniform distribution.

##### 08-back B Counterexample

Profile: `priority-back`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at)`. Cost: 59,000 → 2,014.39, Examined rows: 240,000 → 80, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: In ground-truth data, the 20th match occurs at row 75,020; model inputs are identical to A, producing identical estimates.

#### 09 Projection Columns vs Table Lookups

##### 09-covered A Positive Case

```sql
SELECT id FROM events WHERE event_type = 'click'
```

Profile: `priority-common`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 17,693 → 401.25, Examined rows: 100,000 → 4,000, Output rows: 4,000 → 4,000. 
- **Adoption Location**: `events (Block 1)` accesses via `ref` on `events(event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(event_type)`. Cost: 17,693 → 401.25, Examined rows: 100,000 → 4,000, Output rows: 4,000 → 4,000, Candidate plan eliminates filesort. 
- **Rationale**: InnoDB secondary indexes include the primary key `id`; looking up by `event_type` returns `id` directly without table lookup.

##### 09-lookup B Counterexample

```sql
SELECT payload FROM events WHERE event_type = 'click'
```

Profile: `priority-common`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 17,693 → 801.745, Examined rows: 100,000 → 4,000, Output rows: 4,000 → 4,000. 
- **Adoption Location**: `events (Block 1)` accesses via `ref` on `events(event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(event_type)`. Cost: 17,693 → 801.745, Examined rows: 100,000 → 4,000, Output rows: 4,000 → 4,000, Candidate plan eliminates filesort. 
- **Rationale**: `payload` requires table lookups. A narrow `event_type` index benefits filtering, but a TEXT payload cannot be indexed fully as a secondary key.

#### 10 Covering Index Width

##### 10-sparse A Positive Case

```sql
SELECT customer_id FROM orders WHERE status = 'CANCELLED'
```

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(status, customer_id)`. Cost: 34,000 → 2,007.979, Examined rows: 240,000 → 20,000, Output rows: 20,000 → 20,000, Candidate plan eliminates filesort. 
- **Rationale**: Under sparse matches, appending `customer_id` covers the projection, avoiding wide leaf page reads.

##### 10-dense B Counterexample

```sql
SELECT customer_id FROM orders WHERE status = 'PAID'
```

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(status, customer_id)`. Cost: 34,000 → 20,077.441, Examined rows: 240,000 → 199,999, Output rows: 200,000 → 200,000, Candidate plan eliminates filesort. 
- **Rationale**: Under dense matches, table lookup and wide leaf page costs scale; narrow covering keys remain cheaper.

#### 11 Equivalent Existing Index

A and B use the identical SQL query.

```sql
SELECT * FROM events WHERE event_type = 'click'
```

##### 11-absent A Positive Case

Profile: `priority-common`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 17,693 → 801.745, Examined rows: 100,000 → 4,000, Output rows: 4,000 → 4,000. 
- **Adoption Location**: `events (Block 1)` accesses via `ref` on `events(event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(event_type)`. Cost: 17,693 → 801.745, Examined rows: 100,000 → 4,000, Output rows: 4,000 → 4,000, Candidate plan eliminates filesort. 
- **Rationale**: Lacking an event_type key, selective `click` filtering benefits from point lookups.

##### 11-present B Counterexample

Profile: `existing-event-index`, existing secondary index: `events(event_type)`. 

- **Added Index**: None. No candidate admitted into evaluation. 
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 3,477 → 3,477, Examined rows: 4,000 → 4,000, Output rows: 4,000 → 4,000. 
- **Rationale**: Existing event_type index provides an identical path; adding an index on the same column yields zero marginal benefit.

#### 12 Existing Filter Prefix with Ordering Suffix

A and B use the identical SQL query.

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' ORDER BY created_at DESC LIMIT 20
```

##### 12-prefix A Positive Case

Profile: `existing-prefix-index`, existing secondary index: `orders(tenant_id,status)`. 

- **Formal Recommendation**: `orders(tenant_id, status, created_at)`. Cost: 120,000 → 2,003.6, Examined rows: 100,000 → 20, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status, created_at)`. 
- **Rationale**: Existing index provides only tenant_id and status equality filtering. Appending created_at provides target ordering and early stopping.

##### 12-complete B Counterexample

Profile: `existing-order-index`, existing secondary index: `orders(tenant_id,status,created_at)`. 

- **Added Index**: None. `orders(tenant_id, status)` (candidate not adopted by model). 
- **Report Candidate Benchmark**: Cost: 2,003.6 → 2,003.6, Examined rows: 20 → 20, Output rows: 20 → 20. 
- **Rationale**: Catalog already contains complete filter and order keys; adding identical designs provides zero benefit.

#### 13 Equality Prefix Followed by Range

##### 13-bound A Positive Case

```sql
SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID' AND priority >= 90
```

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, priority)`. Cost: 34,000 → 15,000.8, Examined rows: 240,000 → 24,999, Output rows: 25,000 → 25,000, Candidate plan eliminates filesort. 
- **Rationale**: Both tenant_id and status are fixed to constants, enabling a range scan on priority within their prefix.

##### 13-unbound B Counterexample

```sql
SELECT * FROM orders WHERE status = 'PAID' AND priority >= 90
```

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(priority, tenant_id, status)`. Cost: 34,000 → 22,001, Examined rows: 240,000 → 60,000, Output rows: 50,000 → 50,000, Candidate plan eliminates filesort. 
- **Rationale**: tenant_id is unbound; leading keys on tenant_id cannot narrow priority. A design leading with priority scans the entire table range.

#### 14 Index Merge on OR Branches

##### 14-indexed A Positive Case

```sql
SELECT payload FROM events WHERE user_id = 2000 OR event_type = 'purchase'
```

Profile: `priority-common`. 

- **Formal Recommendation**: `events(user_id)` + `events(event_type)`. Cost: 17,693 → 1,104.951, Examined rows: 100,000 → 1,024, Output rows: 1,024 → 1,024. 
- **Adoption Location**: `events (Block 1)` accesses via `range` on `events(user_id)`; `events (Block 1)` accesses via `range` on `events(event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(user_id)`, `events(event_type)`. Cost: 17,693 → 1,104.951, Examined rows: 100,000 → 1,024, Output rows: 1,024 → 1,024, Candidate plan eliminates filesort. 
- **Rationale**: user_id and event_type branches can be looked up independently and unioned with de-duplication; the combination covers the entire OR.

##### 14-wrapped B Counterexample

```sql
SELECT payload FROM events WHERE user_id = 2000 OR COALESCE(event_type, '') = 'purchase'
```

Profile: `priority-common`. 

- **Added Index**: None. `events(user_id)` (candidate not adopted by model). 
- **Report Candidate Benchmark**: Cost: 17,693 → 17,693, Examined rows: 100,000 → 100,000, Output rows: 10,022 → 10,022. 
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 17,693 → 17,693, Examined rows: 100,000 → 100,000, Output rows: 10,022 → 10,022. 
- **Rationale**: Wrapping event_type in COALESCE eliminates equality range access; scanning user_id alone would omit rows.

#### 15 Parameterized JOIN & Repeated Work

A and B use the identical SQL query.

```sql
SELECT i.price FROM orders AS o LEFT JOIN order_items AS i ON i.order_id = o.id WHERE o.id = 1
```

##### 15-low A Positive Case

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `order_items(order_id)`. Cost: 49,739.28 → 1.55, Examined rows: 490,001 → 3, Output rows: 3 → 3, Candidate plan eliminates filesort. 
- **Rationale**: `orders` is pinned to a single row by primary key; `order_items(order_id)` enables parameterized lookups for alias `i`.

##### 15-high B Counterexample

Profile: `high-fanout`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `order_items(order_id)`. Cost: 49,739.28 → 4.35, Examined rows: 490,001 → 11, Output rows: 3 → 3, Candidate plan eliminates filesort. 
- **Rationale**: Same key binds `i`, but fewer distinct `order_id` values increase matches per lookup. The model lacks exact fanout for individual hot orders.

#### 16 Composite Evidence for Cross-Table UNION

A and B use the identical SQL query.

```sql
SELECT id FROM events WHERE event_type = 'purchase' UNION ALL SELECT id FROM orders WHERE status = 'CANCELLED'
```

##### 16-both A Positive Case

Profile: `priority-common`. 

- **Formal Recommendation**: `events(event_type)` + `orders(status)`. Cost: 51,693 → 2,105.875, Examined rows: 340,000 → 21,000, Output rows: 21,000 → 21,000. 
- **Adoption Location**: `events (Block 1)` accesses via `ref` on `events(event_type)`; `orders (Block 2)` accesses via `ref` on `orders(status)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(event_type)`, `orders(status)`. Cost: 51,693 → 2,105.875, Examined rows: 340,000 → 21,000, Output rows: 21,000 → 21,000, Candidate plan eliminates filesort. 
- **Rationale**: Candidate keys on both branches are adopted; whole-query cost reduction reflects the combination of both actions.

##### 16-one B Counterexample

Profile: `existing-status-index`, existing secondary index: `orders(status)`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 19,703.021 → 2,110.521, Examined rows: 120,000 → 21,000, Output rows: 21,000 → 21,000. 
- **Adoption Location**: `events (Block 1)` accesses via `ref` on `events(event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(event_type)`. Cost: 19,703.021 → 2,110.521, Examined rows: 120,000 → 21,000, Output rows: 21,000 → 21,000, Candidate plan eliminates filesort. 
- **Rationale**: Existing `orders(status)` covers the second branch; adding duplicate keys yields no benefit and is attributed solely to adopted actions.

#### 17 Branch Attribution for Same-Table UNION

##### 17-distinct A Positive Case

```sql
SELECT e.id FROM events AS e WHERE e.event_type = 'purchase' UNION ALL SELECT u.id FROM events AS u WHERE u.user_id = 2000
```

Profile: `priority-common`. 

- **Formal Recommendation**: `events(event_type)` + `events(user_id)`. Cost: 35,386 → 103.157, Examined rows: 200,000 → 1,024, Output rows: 1,024 → 1,024. 
- **Adoption Location**: `e (Block 1)` accesses via `ref` on `events(event_type)`; `u (Block 2)` accesses via `ref` on `events(user_id)`. 
- **Component Benchmark**: Baseline evaluated using existing catalog. 
- **Rationale**: The same `events` table is filtered on event_type and user_id in respective branches, each using dedicated indexes.

##### 17-shared B Counterexample

```sql
SELECT e.id FROM events AS e WHERE e.event_type = 'purchase' UNION ALL SELECT u.id FROM events AS u WHERE u.event_type = 'purchase'
```

Profile: `priority-common`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 35,386 → 201, Examined rows: 200,000 → 2,000, Output rows: 2,000 → 2,000. 
- **Adoption Location**: `e (Block 1)` accesses via `ref` on `events(event_type)`; `u (Block 2)` accesses via `ref` on `events(event_type)`. 
- **Component Benchmark**: Baseline evaluated using existing catalog. 
- **Rationale**: Both branches filter the same column; preserving query block origins requires only a single physical index design.

#### 18 Access Semantics for Equality and NULL

##### 18-nonnull A Positive Case

```sql
SELECT * FROM events WHERE user_id = 2000
```

Profile: `priority-common`. 

- **Formal Recommendation**: `events(user_id)`. Cost: 17,693 → 45.1, Examined rows: 100,000 → 41, Output rows: 41 → 41. 
- **Adoption Location**: `events (Block 1)` accesses via `ref` on `events(user_id)`. 
- **Rationale**: Non-null equality on user_id locates a small fraction of events.

##### 18-equals-null B Counterexample

```sql
SELECT * FROM events WHERE user_id = NULL
```

Profile: `priority-common`. 

- **Added Index**: None. `events(user_id)` (candidate not adopted by model). 
- **Report Candidate Benchmark**: Cost: 0.1 → 0.1, Examined rows: 0 → 0, Output rows: 0 → 0. 
- **Rationale**: `user_id = NULL` evaluates to UNKNOWN/FALSE. The `IS NULL` boundary matches NULLs, but the candidate generator does not recommend for `= NULL`.

##### 18-is-null Boundary Case

```sql
SELECT * FROM events WHERE user_id IS NULL
```

Profile: `priority-common`. 

- **Added Index**: None. No candidate admitted into evaluation. 
- **Rationale**: `IS NULL` matches NULL rows; candidate generator does not emit for this matrix case, differing from equality NULL semantics.

#### 19 Retaining Candidates under Missing Statistics

A and B use the identical SQL query.

```sql
SELECT * FROM events WHERE event_type IN ('purchase', 'click')
```

##### 19-available A Positive Case

Profile: `priority-common`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 17,693 → 1,002.182, Examined rows: 100,000 → 5,000, Output rows: 5,000 → 5,000. 
- **Adoption Location**: `events (Block 1)` accesses via `ref` on `events(event_type)`. 
- **Rationale**: Row count and frequency on event_type suffice to estimate filtering benefits across two IN values.

##### 19-missing B Counterexample

Profile: `missing-stats`. 

- **Added Index**: None. `events(event_type)` (missing table statistics; unquantified). 
- **Rationale**: Lacking table row count evidence, candidate key order is retained but whole-query benefit cannot be quantified into executable advice.

#### 20 Search Budget & Candidate Evaluation Failure

A and B use the identical SQL query.

```sql
SELECT id FROM events WHERE event_type = 'click' UNION ALL SELECT id FROM orders WHERE status = 'CANCELLED'
```

##### 20-complete A Positive Case

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Search Results**: Selected `events(event_type)`, `orders(status)`. Cost: 51,693 → 2,406.625, Examined rows: 340,000 → 24,000, Output rows: 24,000 → 24,000.
- **Rationale**: Budget permits evaluating two individual actions and their combination; completed cost evidence is selected.

##### 20-truncated B Counterexample

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Search Results**: Selected `events(event_type)`. Cost: 51,693 → 34,401.25, Examined rows: 340,000 → 244,000, Output rows: 24,000 → 24,000. 
- `orders(status)` budget truncated; evaluation incomplete. 
- **Rationale**: Unattempted candidates are marked as budget-truncated. Deliberately injected failure boundaries are marked as failed after attempt. Both preserve completed evidence. 

##### 20-failed Boundary Case

```sql
SELECT id FROM events WHERE event_type = 'click' UNION ALL SELECT id FROM orders WHERE status = 'CANCELLED'
```

Profile: `priority-common`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Search Results**: Selected `events(event_type)`. Cost: 51,693 → 34,401.25, Examined rows: 340,000 → 244,000, Output rows: 24,000 → 24,000. 
- `orders(status)` evaluation attempted; synthetic test injection failed. 
- **Rationale**: Synthetic error injected during `orders(status)` evaluation; completed `events(event_type)` evidence is preserved.

<a id="join"></a>

### 2.2 Multi-Table JOIN (Cases J01–J12)

#### J01 Driver Filtering Scale & Repeated Probes

A and B use the identical SQL query.

```sql
SELECT o.id
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH' AND o.status = 'CANCELLED'
```

##### J01-A A Positive Case

Profile: `join-driver-region-rare`. 

- **Formal Recommendation**: `orders(status, customer_id)` + `customers(region)`. Cost: 35,023.75 → 4.851, Examined rows: 250,000 → 16, Output rows: 2 → 2. 
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `customers(region)`; `o (Block 1)` accesses via `ref` on `orders(status, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(status, customer_id)`. Cost: 35,023.75 → 4.851, Examined rows: 250,000 → 16, Output rows: 2 → 2, Candidate plan eliminates filesort. 
- **Rationale**: NORTH matches only 1 customer; customer-driven join probes orders only for the filtered customer.

##### J01-B B Counterexample

Profile: `join-driver-region-common`. 

- **Formal Recommendation**: `orders(status, customer_id)` + `customers(region)`. Cost: 37,773.75 → 5,260.323, Examined rows: 250,000 → 25,008, Output rows: 10,000 → 10,000. 
- **Adoption Location**: `o (Block 1)` accesses via `ref` on `orders(status, customer_id)`; `c (Block 1)` accesses via `ref` on `customers(region)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(status, customer_id)`, `customers(region)`. Cost: 37,773.75 → 5,260.323, Examined rows: 250,000 → 25,008, Output rows: 10,000 → 10,000, Candidate plan eliminates filesort. 
- **Rationale**: NORTH matches 5,000 customers; customer-driven join causes repeated probes. Whole-query cost must reflect actual join direction.

#### J02 Three-Table JOIN Entry Point & Intermediate Rows

A and B use the identical SQL query.

```sql
SELECT c.id, i.price
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
JOIN order_items AS i ON i.order_id = o.id
WHERE c.region = 'NORTH' AND i.sku_id = 42
```

##### J02-A A Positive Case

Profile: `join-chain-sku-rare`. 

- **Formal Recommendation**: `customers(region)` + `order_items(sku_id, order_id, price)`. Cost: 49,808.43 → 86.144, Examined rows: 490,200 → 404, Output rows: 1 → 1. 
- **Adoption Location**: `i (Block 1)` accesses via `ref` on `order_items(sku_id, order_id, price)`; `c (Block 1)` accesses via `ref` on `customers(region)`. 
- **Lowest Component Cost Benchmark**: Adopts `order_items(sku_id, order_id)`, `customers(region)`. Cost: 49,808.43 → 159.206, Examined rows: 490,200 → 404, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: SKU 42 is selective; entering from items on SKU bounds subsequent order and customer lookups.

##### J02-B B Counterexample

Profile: `join-chain-sku-hot`. 

- **Formal Recommendation**: `customers(region)` + `order_items(order_id)` + `orders(customer_id)`. Cost: 90,075.18 → 1,953.786, Examined rows: 598,000 → 7,300, Output rows: 980 → 980. 
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `customers(region)`; `o (Block 1)` accesses via `ref` on `orders(customer_id)`; `i (Block 1)` accesses via `ref` on `order_items(order_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(customer_id)`, `order_items(sku_id, order_id)`. Cost: 90,075.18 → 1,953.786, Examined rows: 598,000 → 7,300, Output rows: 980 → 980, Candidate plan eliminates filesort. 
- **Rationale**: SKU 42 is hot; lookups from items multiply. Entering from customers keeps SKU filtering at the items node.

#### J03 Four-Table JOIN Branch Fanout

A and B use the identical SQL query.

```sql
SELECT c.id, o.id, i.id, e.id
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
JOIN order_items AS i ON i.order_id = o.id
JOIN events AS e
  ON e.tenant_id = c.tenant_id AND e.user_id = c.id
WHERE c.region = 'NORTH' AND e.event_type = 'purchase'
```

##### J03-A A Positive Case

Profile: `join-branch-event-fanout-1`. 

- **Formal Recommendation**: `orders(customer_id)` + `events(event_type, tenant_id, user_id)` + `order_items(order_id)`. Cost: 151,204.861 → 73.221, Examined rows: 1,320,100 → 338, Output rows: 4 → 4. 
- **Adoption Location**: `e (Block 1)` accesses via `ref` on `events(event_type, tenant_id, user_id)`; `o (Block 1)` accesses via `ref` on `orders(customer_id)`; `i (Block 1)` accesses via `ref` on `order_items(order_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(tenant_id, user_id, event_type)`, `orders(customer_id)`, `order_items(order_id)`. Cost: 151,204.861 → 10,107.037, Examined rows: 1,320,100 → 100,172, Output rows: 4 → 4, Candidate plan eliminates filesort. 
- **Rationale**: Each customer has only 1 purchase event; event key aids lookup, while standard join retains matching rows per branch.

##### J03-B B Counterexample

Profile: `join-branch-event-fanout-100`. 

- **Formal Recommendation**: `order_items(order_id)` + `customers(region, id, tenant_id)` + `events(event_type, tenant_id, user_id)` + `orders(customer_id)`. Cost: 190,515.63 → 2,190.711, Examined rows: 840,000 → 10,717, Output rows: 377 → 377. 
- **Adoption Location**: `e (Block 1)` accesses via `ref` on `events(event_type, tenant_id, user_id)`; `c (Block 1)` accesses via `ref` on `customers(region, id, tenant_id)`; `o (Block 1)` accesses via `ref` on `orders(customer_id)`; `i (Block 1)` accesses via `ref` on `order_items(order_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(tenant_id, user_id, event_type)`, `customers(region)`, `orders(customer_id)`, `order_items(order_id)`. Cost: 190,515.63 → 11,232.752, Examined rows: 840,000 → 100,676, Output rows: 377 → 377, Candidate plan eliminates filesort. 
- **Rationale**: Each customer has 100 purchase events; cannot be counted as a single match like semijoins. Joint fanout is verified by independent facts.

#### J04 Multi-Tenant Composite Prefix Binding

##### J04-A A Positive Case

```sql
SELECT o.id
FROM customers AS c
JOIN orders AS o
  ON o.tenant_id = c.tenant_id AND o.customer_id = c.id
WHERE c.region = 'NORTH'
```

Profile: `join-tenant-composite`. 

- **Formal Recommendation**: `orders(customer_id, tenant_id)` + `customers(region, id, tenant_id)`. Cost: 59,062.25 → 79.035, Examined rows: 250,000 → 300, Output rows: 185 → 185. 
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `customers(region, id, tenant_id)`; `o (Block 1)` accesses via `ref` on `orders(customer_id, tenant_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(tenant_id, customer_id)`. Cost: 59,062.25 → 79.098, Examined rows: 250,000 → 300, Output rows: 185 → 185, Candidate plan eliminates filesort. 
- **Rationale**: Both join equalities are explicit in SQL; orders can bind tenant_id and customer_id simultaneously from outer rows.

##### J04-B B Counterexample

```sql
SELECT o.id
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH'
```

Profile: `join-tenant-composite`. 

- **Formal Recommendation**: `orders(customer_id)` + `customers(region)`. Cost: 47,278.75 → 569.01, Examined rows: 250,000 → 2,500, Output rows: 2,400 → 2,400. 
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `customers(region)`; `o (Block 1)` accesses via `ref` on `orders(customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(customer_id)`. Cost: 47,278.75 → 569.01, Examined rows: 250,000 → 2,500, Output rows: 2,400 → 2,400, Candidate plan eliminates filesort. 
- **Rationale**: SQL omits tenant_id join equality. Even if tenant IDs align in fixtures, only customer_id provides lookup parameters.

#### J05 LEFT JOIN ON vs WHERE Clause Semantics

##### J05-A A Positive Case

```sql
SELECT c.id, o.id
FROM customers AS c
LEFT JOIN orders AS o
  ON o.customer_id = c.id AND o.status = 'PAID'
WHERE c.region = 'NORTH'
```

Profile: `join-left-on-where`. 

- **Formal Recommendation**: `orders(customer_id, status)` + `customers(region)`. Cost: 2,435,032.35 → 577.61, Examined rows: 250,000 → 2,500, Output rows: 100 → 100. 
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `customers(region)`; `o (Block 1)` accesses via `ref` on `orders(customer_id, status)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(customer_id, status)`. Cost: 2,435,032.35 → 577.61, Examined rows: 250,000 → 2,500, Output rows: 100 → 100, Candidate plan eliminates filesort. 
- **Rationale**: status in ON clause filters order matching; unmatched customers are preserved with NULL-extension.

##### J05-B B Counterexample

```sql
SELECT c.id, o.id
FROM customers AS c
LEFT JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH' AND o.status = 'PAID'
```

Profile: `join-left-on-where`. 

- **Formal Recommendation**: `orders(status, customer_id)` + `customers(region)`. Cost: 49,432.25 → 310.51, Examined rows: 250,000 → 1,300, Output rows: 100 → 100. 
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `customers(region)`; `o (Block 1)` accesses via `ref` on `orders(status, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(customer_id, status)`. Cost: 49,432.25 → 577.51, Examined rows: 250,000 → 2,500, Output rows: 100 → 100, Candidate plan eliminates filesort. 
- **Rationale**: status in WHERE clause rejects NULL-extended rows; candidate generation and cost must reflect the modified filter placement.

#### J06 Nesting INNER JOIN with LEFT JOIN

##### J06-A A Positive Case

```sql
SELECT c.id, o.id, i.id
FROM customers AS c
LEFT JOIN (
  orders AS o JOIN order_items AS i ON i.order_id = o.id
) ON o.customer_id = c.id
WHERE c.region = 'NORTH'
```

Profile: `join-mixed-parentheses`. 

- **Added Index**: None. `orders(customer_id, id)`, `customers(id, region)`, `customers(region, id)`, `orders(customer_id)`, `customers(region)`, `order_items(order_id)` (benefit below recommendation threshold).
- **Report Candidate Benchmark**: Cost: 129,360,084,762.18 → 129,360,073,236.778, Examined rows: 740,000 → 730,100, Output rows: 4,900 → 4,900. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(customer_id)`, `order_items(order_id)`. Cost: 129,360,084,762.18 → 129,360,073,236.778, Examined rows: 740,000 → 730,100, Output rows: 4,900 → 4,900, Candidate plan eliminates filesort. 
- **Rationale**: Right side evaluates INNER JOIN between orders and order_items first, then top-level LEFT JOIN preserves unmatched customers.

##### J06-B B Counterexample

```sql
SELECT c.id, o.id, i.id
FROM (customers AS c LEFT JOIN orders AS o ON o.customer_id = c.id)
JOIN order_items AS i ON i.order_id = o.id
WHERE c.region = 'NORTH'
```

Profile: `join-mixed-parentheses`. 

- **Formal Recommendation**: `orders(customer_id, id)` + `order_items(order_id)` + `customers(region)`. Cost: 1,176,002,484,762.18 → 117,649,721.01, Examined rows: 740,000 → 492,500, Output rows: 4,900 → 4,900. 
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `customers(region)`; `o (Block 1)` accesses via `ref` on `orders(customer_id, id)`; `i (Block 1)` accesses via `index` on `order_items(order_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(customer_id)`, `order_items(order_id)`. Cost: 1,176,002,484,762.18 → 117,649,721.01, Examined rows: 740,000 → 492,500, Output rows: 4,900 → 4,900, Candidate plan eliminates filesort. 
- **Rationale**: Orders are LEFT JOINed first, then order_items are INNER JOINed, filtering out unmatched customers. Indexes must serve the physical join tree.

#### J07 Ordering Attribution Across JOINs

##### J07-A A Positive Case

```sql
SELECT o.id, c.tier
FROM orders AS o
JOIN customers AS c ON c.id = o.customer_id
WHERE o.tenant_id = 1001 AND o.status = 'PAID'
ORDER BY o.created_at DESC, o.id DESC
LIMIT 20
```

Profile: `join-topn-driver-order`. 

- **Formal Recommendation**: `orders(tenant_id, status, customer_id)`. Cost: 51,523.75 → 4,523.75, Examined rows: 250,000 → 20,000, Output rows: 20 → 20. 
- **Adoption Location**: `o (Block 1)` accesses via `ref` on `orders(tenant_id, status, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at, id)`. Cost: 51,523.75 → 37,523.75, Examined rows: 250,000 → 110,000, Output rows: 20 → 20, Candidate retains filesort. 
- **Rationale**: Target ordering originates from the order-driven side. Preserving order on created_at and PK serves Top-N. Public report selects lookup key.

##### J07-B B Counterexample

```sql
SELECT o.id, c.tier
FROM orders AS o
JOIN customers AS c ON c.id = o.customer_id
WHERE o.tenant_id = 1001 AND o.status = 'PAID'
ORDER BY c.tier DESC, o.id DESC
LIMIT 20
```

Profile: `join-topn-driver-order`. 

- **Formal Recommendation**: `orders(tenant_id, status, customer_id)`. Cost: 51,523.75 → 4,523.75, Examined rows: 250,000 → 20,000, Output rows: 20 → 20. 
- **Adoption Location**: `o (Block 1)` accesses via `ref` on `orders(tenant_id, status, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at, id)`. Cost: 51,523.75 → 37,523.75, Examined rows: 250,000 → 110,000, Output rows: 20 → 20, Candidate retains filesort. 
- **Rationale**: Target ordering comes from customer tier; order index cannot prove customer tier ordering. Filesort on customer tier remains.

##### J07-detail-order Boundary Case

```sql
SELECT o.id, i.id, i.price
FROM orders AS o
JOIN order_items AS i ON i.order_id = o.id
WHERE o.tenant_id = 1001 AND o.status = 'PAID'
ORDER BY i.price DESC, o.id DESC, i.id DESC
LIMIT 20
```

Profile: `join-topn-driver-order`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `order_items(order_id, price)`. Cost: 143,655.13 → 92,590.264, Examined rows: 730,000 → 440,000, Output rows: 20 → 20, Candidate retains filesort. 
- **Rationale**: ORDER BY leads with `i.price`. Order items are ordered locally per order, but cannot prove global price ordering across orders.

#### J08 LIMIT Constraints on JOIN Output Rows

A and B use the identical SQL query.

```sql
SELECT o.id, i.id, i.price
FROM orders AS o
JOIN order_items AS i ON i.order_id = o.id
WHERE o.tenant_id = 1001 AND o.status = 'PAID'
ORDER BY o.created_at DESC, o.id DESC, i.id DESC
LIMIT 20
```

##### J08-A A Positive Case

Profile: `join-topn-fanout-1`. 

- **Formal Recommendation**: `order_items(order_id, price)` + `orders(tenant_id, status, id, created_at)`. Cost: 111,780.13 → 6,788.186, Examined rows: 730,000 → 29,200, Output rows: 20 → 20. 
- **Adoption Location**: `o (Block 1)` accesses via `ref` on `orders(tenant_id, status, id, created_at)`; `i (Block 1)` accesses via `ref` on `order_items(order_id, price)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at, id)`, `order_items(order_id, id)`. Cost: 111,780.13 → 6,788.186, Examined rows: 730,000 → 29,200, Output rows: 20 → 20, Candidate retains filesort. 
- **Rationale**: With 1 item per order, examined orders correlate with output rows. Recommended detail key covers price, avoiding table lookups.

##### J08-B B Counterexample

Profile: `join-topn-fanout-20`. 

- **Formal Recommendation**: `order_items(order_id, price)` + `orders(tenant_id, status, id, created_at)`. Cost: 111,780.13 → 6,788.186, Examined rows: 730,000 → 29,200, Output rows: 20 → 20. 
- **Adoption Location**: `o (Block 1)` accesses via `ref` on `orders(tenant_id, status, id, created_at)`; `i (Block 1)` accesses via `ref` on `order_items(order_id, price)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at, id)`, `order_items(order_id, id)`. Cost: 111,780.13 → 6,788.186, Examined rows: 730,000 → 29,200, Output rows: 20 → 20, Candidate retains filesort. 
- **Rationale**: With 20 items per order, an outer probe produces multiple rows. Recommended detail key covers price, reducing lookups under high fanout.

#### J09 Column Scope for Covering Indexes on JOINs

##### J09-A A Positive Case

```sql
SELECT o.id, i.id
FROM orders AS o
JOIN order_items AS i ON i.order_id = o.id
WHERE o.tenant_id = 1001 AND i.sku_id = 42
```

Profile: `join-cover-filter-column`. 

- **Formal Recommendation**: `order_items(sku_id, order_id)`. Cost: 74,248.58 → 31,544.17, Examined rows: 560,029 → 140,058, Output rows: 35,015 → 35,015. 
- **Adoption Location**: `i (Block 1)` accesses via `ref` on `order_items(sku_id, order_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `order_items(order_id, sku_id)`. Cost: 74,248.58 → 73,726.15, Examined rows: 560,029 → 560,029, Output rows: 35,015 → 35,015, Candidate plan eliminates filesort. 
- **Rationale**: Item-driven lookup requires order_id for join. sku_id and order_id cover required item columns alongside implicit primary keys.

##### J09-B B Counterexample

```sql
SELECT o.id, i.id
FROM orders AS o
JOIN order_items AS i ON i.order_id = o.id
WHERE o.tenant_id = 1001 AND i.sku_id = 42 AND i.quantity >= 3
```

Profile: `join-cover-filter-column`. 

- **Formal Recommendation**: `order_items(sku_id)`. Cost: 64,444.38 → 22,447.28, Examined rows: 532,017 → 112,046, Output rows: 21,009 → 21,009. 
- **Adoption Location**: `i (Block 1)` accesses via `ref` on `order_items(sku_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `order_items(order_id, sku_id, quantity)`. Cost: 64,444.38 → 63,985.95, Examined rows: 532,017 → 532,017, Output rows: 21,009 → 21,009, Candidate plan eliminates filesort. 
- **Rationale**: Adding quantity filter requires quantity in covering index. Agent selects narrow sku_id key; composite coverage is checked in benchmarks.

#### J10 Index Attribution in Self-Joins

A and B use the identical SQL query.

```sql
SELECT p.id, v.id
FROM events AS p
JOIN events AS v
  ON v.tenant_id = p.tenant_id AND v.user_id = p.user_id
WHERE p.event_type = 'purchase' AND v.occurred_at >= '2026-01-01'
```

##### J10-A A Positive Case

Profile: `join-self-no-secondary`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 35,486.2 → 401.136, Examined rows: 200,000 → 2,000, Output rows: 3 → 3. 
- **Adoption Location**: `v (Block 1)` accesses via `ref` on `events(event_type)`; `p (Block 1)` accesses via `ref` on `events(event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(event_type, tenant_id, user_id)`. Cost: 35,486.2 → 217.308, Examined rows: 200,000 → 1,333, Output rows: 3 → 3, Candidate plan eliminates filesort. 
- **Rationale**: `p` filters on purchase; `v` probes on tenant, user, and time. Both accesses on the same physical table are audited separately.

##### J10-B B Counterexample

Profile: `join-self-existing-probe`, existing secondary index: `existing_event_probe → events(tenant_id,user_id,occurred_at)`. 

- **Formal Recommendation**: `events(event_type)`. Cost: 10,282.1 → 333.6, Examined rows: 100,666 → 1,666, Output rows: 3 → 3. 
- **Adoption Location**: `p (Block 1)` accesses via `ref` on `events(event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(event_type, tenant_id, user_id)`. Cost: 10,282.1 → 217.308, Examined rows: 100,666 → 1,333, Output rows: 3 → 3, Candidate plan eliminates filesort. 
- **Rationale**: `v` already has a probe index; benefits are credited to actual accesses without double-counting existing keys.

#### J11 Presence vs Absence of Join Predicates

##### J11-A A Positive Case

```sql
SELECT c.id, o.id
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH'
```

Profile: `join-disconnected-graph`. 

- **Formal Recommendation**: `orders(customer_id)` + `customers(region)`. Cost: 47,278.75 → 569.01, Examined rows: 250,000 → 2,500, Output rows: 2,400 → 2,400. 
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `customers(region)`; `o (Block 1)` accesses via `ref` on `orders(customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(customer_id)`. Cost: 47,278.75 → 569.01, Examined rows: 250,000 → 2,500, Output rows: 2,400 → 2,400, Candidate plan eliminates filesort. 
- **Rationale**: Explicit `customer_id = c.id` provides executable parameterized lookups.

##### J11-B B Counterexample

```sql
SELECT c.id, o.id
FROM customers AS c
CROSS JOIN orders AS o
WHERE c.region = 'NORTH'
```

Profile: `join-disconnected-graph`. 

- **Added Index**: None. `customers(region)` (query shape unsupported in current whole-query model). 
- **Component Benchmark**: Logical planner reports Cartesian product boundary lacking ON conditions. 
- **Rationale**: CROSS JOIN lacks join equalities; lookups cannot be inferred from business relationships. Benchmarks record Cartesian boundary.

#### J12 Equi-Join vs Non-Equi Outer Join

##### J12-A A Positive Case

```sql
SELECT c.id, o.id
FROM customers AS c
LEFT JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH'
```

Profile: `join-theta-boundary`. 

- **Formal Recommendation**: `customers(region)` + `orders(customer_id)`. Cost: 2,435,023.75 → 569.01, Examined rows: 250,000 → 2,500, Output rows: 2,400 → 2,400. 
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `customers(region)`; `o (Block 1)` accesses via `ref` on `orders(customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(customer_id)`. Cost: 2,435,023.75 → 569.01, Examined rows: 250,000 → 2,500, Output rows: 2,400 → 2,400, Candidate plan eliminates filesort. 
- **Rationale**: Equi-join binds point lookups for orders per customer; unmatched customers are preserved.

##### J12-B B Counterexample

```sql
SELECT c.id, o.id
FROM customers AS c
LEFT JOIN orders AS o ON o.customer_id > c.id
WHERE c.region = 'NORTH'
```

Profile: `join-theta-boundary`. 

- **Added Index**: None. `customers(region)` (benefit below recommendation threshold). 
- **Report Candidate Benchmark**: Cost: 3,401,023.75 → 3,400,010.277, Examined rows: 24,010,000 → 24,000,100, Output rows: 7,920,000 → 7,920,000. 
- **Lowest Component Cost Benchmark**: Adopts `customers(region)`, `orders(customer_id)`. Cost: 3,401,023.75 → 2,407,460.277, Examined rows: 24,010,000 → 24,000,100, Output rows: 7,920,000 → 7,920,000, Candidate plan eliminates filesort. 
- **Rationale**: Greater-than inequality alters matching ranges, preventing reuse of equi-join ref prefix and cost proofs.

<a id="subquery"></a>

### 2.3 Subqueries, Derived Tables & CTEs (Cases SQ01–SQ14)

#### SQ01 Repeated Probes in Correlated EXISTS

A and B use the identical SQL query.

```sql
SELECT c.id
FROM customers AS c
WHERE c.tenant_id = 1001
  AND EXISTS (
    SELECT 1
    FROM orders AS o
    WHERE o.customer_id = c.id
      AND o.status = 'CANCELLED'
  )
```

##### SQ01-A A Positive Case

Profile: `exists-many-drivers`, existing secondary index: `existing_customer_tenant → customers(tenant_id)`. 

- **Formal Recommendation**: `orders(customer_id, status)`. Cost: 35,504.652 → 4,224.885, Examined rows: 248,004 → 241,000, Output rows: 8,000 → 8,000. 
- **Adoption Location**: `o (Block 2)` accesses via `index` on `orders(customer_id, status)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(customer_id)`. Cost: 35,504.652 → 1,531.052, Examined rows: 248,004 → 8,028, Output rows: 8,000 → 8,000, Candidate plan eliminates filesort. 
- **Rationale**: Many outer customer candidates; composite key on orders reduces work per EXISTS probe, scaling with outer row volume.

##### SQ01-B B Counterexample

Profile: `exists-few-drivers`, existing secondary index: `existing_customer_tenant → customers(tenant_id)`. 

- **Formal Recommendation**: `orders(customer_id, status)`. Cost: 34,301.956 → 85.456, Examined rows: 240,012 → 22, Output rows: 10 → 10. 
- **Adoption Location**: `o (Block 2)` accesses via `ref` on `orders(customer_id, status)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(customer_id, status)`. Cost: 34,301.956 → 85.456, Examined rows: 240,012 → 22, Output rows: 10 → 10, Candidate plan eliminates filesort. 
- **Rationale**: Few outer customer candidates; probe iterations decrease accordingly. Cumulative benefits from Case A cannot be assumed.

#### SQ02 NOT EXISTS with Inner NULLs

A and B use the identical SQL query.

```sql
SELECT c.id
FROM customers AS c
WHERE NOT EXISTS (
  SELECT 1
  FROM events AS e
  WHERE e.user_id = c.id
    AND e.event_type = 'purchase'
)
```

##### SQ02-A A Positive Case

Profile: `anti-no-null`. 

- **Formal Recommendation**: `events(user_id, event_type)`. Cost: 19,231.75 → 1,643.493, Examined rows: 110,000 → 11,041, Output rows: 10,000 → 10,000. 
- **Adoption Location**: `e (Block 2)` accesses via `ref` on `events(user_id, event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(user_id)`. Cost: 19,231.75 → 1,557.574, Examined rows: 110,000 → 10,099, Output rows: 10,000 → 10,000, Candidate plan eliminates filesort. 
- **Rationale**: Inner side searches for matches via correlated equalities. Antijoin probes matching keys; outer row preservation depends on match absence.

##### SQ02-B B Counterexample

Profile: `anti-with-null`. 

- **Formal Recommendation**: `events(user_id, event_type)`. Cost: 19,231.75 → 1,643.49, Examined rows: 110,000 → 11,041, Output rows: 10,000 → 10,000. 
- **Adoption Location**: `e (Block 2)` accesses via `ref` on `events(user_id, event_type)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(user_id)`. Cost: 19,231.75 → 1,558.46, Examined rows: 110,000 → 10,099, Output rows: 10,000 → 10,000, Candidate plan eliminates filesort. 
- **Rationale**: Adding inner NULL does not match outer id in equi-join, avoiding global exclusion seen in NOT IN.

#### SQ03 Duplicate Inner Keys in IN Subqueries

A and B use the identical SQL query.

```sql
SELECT c.id
FROM customers AS c
WHERE c.id IN (
  SELECT o.customer_id
  FROM orders AS o
  WHERE o.status = 'PAID'
)
```

##### SQ03-A A Positive Case

Profile: `in-high-ndv`. 

- **Formal Recommendation**: `orders(status, customer_id)`. Cost: 89,001 → 64,991.465, Examined rows: 340,000 → 199,500, Output rows: 1 → 1. 
- **Adoption Location**: `o (Block 2)` accesses via `ref` on `orders(status, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(status, customer_id)`. Cost: 89,001 → 64,991.465, Examined rows: 340,000 → 199,500, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: IN checks membership in the filtered inner set; index accelerates set formation or membership lookup.

##### SQ03-B B Counterexample

Profile: `in-low-ndv`. 

- **Formal Recommendation**: `orders(status, customer_id)`. Cost: 89,001 → 64,991.465, Examined rows: 340,000 → 199,500, Output rows: 1 → 1. 
- **Adoption Location**: `o (Block 2)` accesses via `ref` on `orders(status, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(status, customer_id)`. Cost: 89,001 → 64,991.465, Examined rows: 340,000 → 199,500, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: Fewer distinct inner customers with higher multiplicity. Duplicate inner values may increase inner work without duplicating outer rows.

#### SQ04 NULL Evaluation in NOT IN

A and B use the identical SQL query.

```sql
SELECT c.id
FROM customers AS c
WHERE c.id NOT IN (
  SELECT e.user_id
  FROM events AS e
)
```

##### SQ04-A A Positive Case

Profile: `not-in-null-free-data`. 

- **Added Index**: None. No candidate admitted into evaluation. 
- **Lowest Component Cost Benchmark**: Adopts `events(user_id)`. Cost: 29,217.75 → 21,556, Examined rows: 110,000 → 110,000, Output rows: 10,000 → 10,000, Candidate plan eliminates filesort. 
- **Rationale**: Fixture contains no NULLs, but column is nullable. Model must enforce NULL-aware semantics rather than assuming non-null data.

##### SQ04-B B Counterexample

Profile: `not-in-one-null`. 

- **Added Index**: None. No candidate admitted into evaluation. 
- **Lowest Component Cost Benchmark**: Adopts `events(user_id)`. Cost: 29,217.75 → 21,556, Examined rows: 110,000 → 110,000, Output rows: 0 → 0, Candidate plan eliminates filesort. 
- **Rationale**: An additional inner NULL changes NOT IN WHERE outcome to UNKNOWN. Index scanning cannot bypass this evaluation.

#### SQ05 Scalar Subquery Invocation Count

##### SQ05-A A Positive Case

```sql
SELECT o.id
FROM orders AS o
WHERE o.amount > (
  SELECT AVG(x.amount)
  FROM orders AS x
  WHERE x.tenant_id = 1001
)
```

Profile: `sq05-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, amount)`. Cost: 80,000 → 48,135.625, Examined rows: 480,000 → 360,000, Output rows: 240,000 → 240,000, Candidate plan eliminates filesort. 
- **Rationale**: Subquery tenant_id is constant; AVG is evaluated once, and inner index reduces input rows to the aggregation.

##### SQ05-B B Counterexample

```sql
SELECT o.id
FROM orders AS o
WHERE o.amount > (
  SELECT AVG(x.amount)
  FROM orders AS x
  WHERE x.tenant_id = o.tenant_id
)
```

Profile: `sq05-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, amount)`. Cost: 8,736,034,000 → 1,550,832,090.25, Examined rows: 57,600,240,000 → 4,431,120,000, Output rows: 79,992 → 79,992, Candidate plan eliminates filesort. 
- **Rationale**: Subquery tenant_id binds to outer query. Reuse depends on plan choices; correlated work cannot be billed as a single evaluation.

#### SQ06 Correlated Aggregation in SELECT List

##### SQ06-A A Positive Case

```sql
SELECT c.id,
       (SELECT SUM(o.amount)
        FROM orders AS o
        WHERE o.customer_id = c.id) AS total_amount
FROM customers AS c
WHERE c.tenant_id = 1001
ORDER BY c.id
LIMIT 1
```

Profile: `sq06-shared`, existing secondary index: `existing_customer_tenant → customers(tenant_id)`. 

- **Formal Recommendation**: `orders(customer_id, amount)`. Cost: 35,101.452 → 1,104.113, Examined rows: 241,004 → 1,028, Output rows: 1 → 1. 
- **Adoption Location**: `o (Block 2)` accesses via `ref` on `orders(customer_id, amount)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(customer_id, amount)`. Cost: 35,101.452 → 1,104.113, Examined rows: 241,004 → 1,028, Output rows: 1 → 1, Candidate retains filesort. 
- **Rationale**: Outer LIMIT 1 requires fewer inner order SUM computations. Inner index locates orders for current customer.

##### SQ06-B B Counterexample

```sql
SELECT c.id,
       (SELECT SUM(o.amount)
        FROM orders AS o
        WHERE o.customer_id = c.id) AS total_amount
FROM customers AS c
WHERE c.tenant_id = 1001
ORDER BY c.id
LIMIT 100
```

Profile: `sq06-shared`, existing secondary index: `existing_customer_tenant → customers(tenant_id)`. 

- **Formal Recommendation**: `orders(customer_id, amount)`. Cost: 3,401,131.152 → 1,397.212, Examined rows: 24,001,004 → 3,404, Output rows: 100 → 100. 
- **Adoption Location**: `o (Block 2)` accesses via `ref` on `orders(customer_id, amount)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(customer_id, amount)`. Cost: 3,401,131.152 → 1,397.212, Examined rows: 24,001,004 → 3,404, Output rows: 100 → 100, Candidate retains filesort. 
- **Rationale**: Outer LIMIT 100 expands customer evaluations; inner probe work scales accordingly.

#### SQ07 Correlated Scalars with AND vs OR

##### SQ07-A A Positive Case

```sql
SELECT o.id
FROM orders AS o
WHERE o.tenant_id = 1001
  AND o.amount > (
    SELECT AVG(x.amount)
    FROM orders AS x
    WHERE x.customer_id = o.customer_id
  )
LIMIT 20
```

Profile: `sq07-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(customer_id, amount)`. Cost: 2,220,617.222 → 529.448, Examined rows: 14,401,561 → 1,561, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: AND allows tenant_id to filter outer rows first; correlated AVG evaluates per bound customer_id.

##### SQ07-B B Counterexample

```sql
SELECT o.id
FROM orders AS o
WHERE o.tenant_id = 1001
   OR o.amount > (
     SELECT AVG(x.amount)
     FROM orders AS x
     WHERE x.customer_id = o.customer_id
   )
LIMIT 20
```

Profile: `sq07-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(customer_id, amount)`. Cost: 2,220,617.822 → 520.949, Examined rows: 14,401,501 → 1,501, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: The other OR branch may evaluate to TRUE. Bounding outer scan by tenant_id prefix alone would omit qualifying rows.

#### SQ08 Correlated Top-1 vs Total Ordering

##### SQ08-A A Positive Case

```sql
SELECT c.id,
       (SELECT o.amount
        FROM orders AS o
        WHERE o.customer_id = c.id
        ORDER BY o.created_at DESC, o.id DESC
        LIMIT 1) AS latest_amount
FROM customers AS c
WHERE c.tenant_id = 1001
```

Profile: `sq08-shared`, existing secondary index: `existing_customer_tenant → customers(tenant_id)`. 

- **Formal Recommendation**: `orders(customer_id, amount, created_at)`. Cost: 34,003,101.152 → 5,773.102, Examined rows: 240,001,004 → 25,004, Output rows: 1,000 → 1,000. 
- **Adoption Location**: `o (Block 2)` accesses via `ref` on `orders(customer_id, amount, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(customer_id, created_at, id, amount)`. Cost: 34,003,101.152 → 501.152, Examined rows: 240,001,004 → 2,004, Output rows: 1,000 → 1,000, Candidate plan eliminates filesort. 
- **Rationale**: created_at and implicit PK id directions align; first order per customer is retrieved in order. Recommended key puts amount first for coverage.

##### SQ08-B B Counterexample

```sql
SELECT c.id,
       (SELECT o.amount
        FROM orders AS o
        WHERE o.customer_id = c.id
        ORDER BY o.created_at DESC, o.id ASC
        LIMIT 1) AS latest_amount
FROM customers AS c
WHERE c.tenant_id = 1001
```

Profile: `sq08-shared`, existing secondary index: `existing_customer_tenant → customers(tenant_id)`. 

- **Formal Recommendation**: `orders(customer_id, amount, created_at)`. Cost: 34,003,101.152 → 5,773.102, Examined rows: 240,001,004 → 25,004, Output rows: 1,000 → 1,000. 
- **Adoption Location**: `o (Block 2)` accesses via `ref` on `orders(customer_id, amount, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(customer_id, created_at, id, amount)`. Cost: 34,003,101.152 → 5,776.227, Examined rows: 240,001,004 → 25,004, Output rows: 1,000 → 1,000, Candidate retains filesort. 
- **Rationale**: created_at and id have opposite directions; full reverse scan cannot satisfy mixed directions. Filesort cannot be eliminated for LIMIT 1.

#### SQ09 Index Attribution in Nested EXISTS

A and B use the identical SQL query.

```sql
SELECT c.id, c.email
FROM customers AS c
WHERE c.tenant_id = 1001
  AND EXISTS (
    SELECT 1
    FROM orders AS o
    WHERE o.customer_id = c.id
      AND o.tenant_id = c.tenant_id
      AND o.status = 'PAID'
      AND EXISTS (
        SELECT 1
        FROM order_items AS i
        WHERE i.order_id = o.id
          AND i.sku_id = 9001
      )
  )
ORDER BY c.id
LIMIT 50
```

##### SQ09-A A Positive Case

Profile: `nested-exists-missing-inner-index`, existing secondary index: `existing_customer_tenant → customers(tenant_id)`.

- **Formal Recommendation** (verified 2026-11-25 offline): `order_items(sku_id, order_id)` + `orders(customer_id, tenant_id, status)`. Cost: 147,784.47 → 193.49 (-99.87%), Examined rows: 576,158 → 556 (-99.90%), Output rows: 50 → 50, Startup cost: 147,784.47 → 12.92.
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `existing_customer_tenant` with order-first Top-50 early stopping; `o (Block 2)` accesses via `ref` on `idx_orders_customer_id_tenant_id_status`; `i (Block 3)` accesses via `ref` on `idx_order_items_sku_id_order_id`. `customers(tenant_id, email)` is rejected with zero marginal benefit (`CANDIDATE_INDEX_NOT_USED`).
- **Lowest Component Cost Benchmark**: Adopts `order_items(order_id, sku_id)`. Cost: 147,784.47 → 193.49, Examined rows: 576,158 → 556, Output rows: 50 → 50.
- **Rationale**: Deepest level lacks `order_id, sku_id` probe key; recommending candidate indexes on `order_items` and `orders` enables nested parameterized existence probes with customer-driven ordered streaming and LIMIT 50 early stopping, while `customers(tenant_id, email)` provides no incremental benefit.

##### SQ09-B B Counterexample

Profile: `nested-exists-existing-inner-index`, existing secondary index: `existing_customer_tenant → customers(tenant_id)`, `existing_item_order_sku → order_items(order_id,sku_id)`.

- **Formal Recommendation**: Recommends `orders(customer_id, tenant_id, status)` (Execution DDL: `CREATE INDEX idx_orders_customer_i_tenant_id_status ON index_fixture.orders (customer_id, tenant_id, status)`).
- **Internal Whole-Query Model Benchmark** (verified 2026-11-25 offline): Cost: 147,285.54 → 195.69 (-99.87%), Examined rows: 576,158 → 556 (-99.90%), Output rows: 50 → 50. Startup cost: 147,285.54 → 12.92.
  > [!NOTE]
  > These metrics represent internal whole-query model work units (`INTERNAL_COST_UNIT`) and estimated rows examined, not MySQL native EXPLAIN cost or live wall-clock execution time. In the 2026-11-22 live isolated container qualification (MySQL 8.0.36), median wall-clock dropped from 182.6 ms to 1.02 ms and storage engine handler read counts dropped from 305,002 to 150.
- **Adoption Location**: `c (Block 1)` accesses via `ref` on `existing_customer_tenant` with order-first Top-50 early stopping; `o (Block 2)` accesses via `ref` on `idx_orders_customer_id_tenant_id_status` (parameterized existence probe); `i (Block 3)` accesses via `ref` on `existing_item_order_sku`.
- **Rationale**: While `order_items` already possesses an existing probe key, adding the middle-tier order key enables customer-driven ordered streaming with short-circuit parameterized probes for `EXISTS`, eliminating outer orders full scan, duplicate weedout joins, and filesort.

#### SQ10 JOINs Inside IN Subqueries

##### SQ10-A A Positive Case

```sql
SELECT c.id
FROM customers AS c
WHERE c.id IN (
  SELECT o.customer_id
  FROM orders AS o
  JOIN order_items AS i ON i.order_id = o.id
  WHERE o.status = 'PAID'
    AND i.price BETWEEN 18 AND 33
)
```

Profile: `sq10-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `order_items(price, order_id)`. Cost: 183,673.13 → 164,906.747, Examined rows: 790,534 → 452,434, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: Standard price range serves as item access evidence; filtering and order join are billed to the inner query.

##### SQ10-B B Counterexample

```sql
SELECT c.id
FROM customers AS c
WHERE c.id IN (
  SELECT o.customer_id
  FROM orders AS o
  JOIN order_items AS i ON i.order_id = o.id
  WHERE o.status = 'PAID'
    AND ABS(i.price) BETWEEN 18 AND 33
)
```

Profile: `sq10-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `order_items(price, order_id)`. Cost: 96,239.73 → 95,717.3, Examined rows: 594,342 → 594,342, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: `ABS(price)` wraps range column; standard price index cannot bound the expression. Join column still serves lookups.

#### SQ11 Correlation Determined by Reference Binding

##### SQ11-A A Positive Case

```sql
SELECT o.id
FROM orders AS o
WHERE o.id IN (
  SELECT x.id
  FROM orders AS x
  WHERE x.tenant_id = o.tenant_id
    AND x.priority >= 90
)
```

Profile: `sq11-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, priority)`. Cost: 68,000 → 25,690.1, Examined rows: 480,000 → 244,616, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: Inner `x.tenant_id` references outer `o`; inner access is evaluated per external correlation binding.

##### SQ11-B B Counterexample

```sql
SELECT o.id
FROM orders AS o
WHERE o.id IN (
  SELECT x.id
  FROM orders AS x
  WHERE x.tenant_id = 1001
    AND x.priority >= 90
)
```

Profile: `sq11-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, priority)`. Cost: 50,501 → 22,589.716, Examined rows: 270,000 → 60,000, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: Replaced with a constant; while both queries scan orders, the subquery is evaluated as an uncorrelated subquery.

#### SQ12 Pushdown Boundaries for Derived Table LIMIT

##### SQ12-A A Positive Case

```sql
SELECT d.id
FROM (
  SELECT id, priority, created_at
  FROM orders
  WHERE tenant_id = 1001
  ORDER BY created_at DESC
) AS d
WHERE d.priority >= 90
```

Profile: `sq12-shared`. 

- **Formal Recommendation**: `orders(tenant_id, created_at, priority)`. Cost: 35,301 → 392.073, Examined rows: 241,000 → 1,900, Output rows: 334 → 334. 
- **Adoption Location**: `orders (Block 2)` accesses via `ref` on `orders(tenant_id, created_at, priority)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, created_at)`. Cost: 35,301 → 1,291, Examined rows: 241,000 → 1,900, Output rows: 334 → 334, Candidate plan eliminates filesort. 
- **Rationale**: Without LIMIT in derived block, priority filtering pushes down to producer when semantic conditions hold.

##### SQ12-B B Counterexample

```sql
SELECT d.id
FROM (
  SELECT id, priority, created_at
  FROM orders
  WHERE tenant_id = 1001
  ORDER BY created_at DESC
  LIMIT 100
) AS d
WHERE d.priority >= 90
```

Profile: `sq12-shared`. 

- **Formal Recommendation**: `orders(tenant_id, created_at, priority)`. Cost: 35,031 → 122.073, Examined rows: 240,100 → 1,000, Output rows: 34 → 34. 
- **Adoption Location**: `orders (Block 2)` accesses via `ref` on `orders(tenant_id, created_at, priority)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, created_at)`. Cost: 35,031 → 1,021, Examined rows: 240,100 → 1,000, Output rows: 34 → 34, Candidate plan eliminates filesort. 
- **Rationale**: Inner query takes 100 rows by time before filtering priority. Pushing filter down alters row set. Key feeds derived block on tenant and time.

#### SQ13 Nested Aggregation and HAVING

##### SQ13-A A Positive Case

```sql
SELECT d.customer_id
FROM (
  SELECT customer_id, SUM(amount) AS total
  FROM orders
  WHERE status = 'PAID'
  GROUP BY customer_id
) AS d
```

Profile: `sq13-shared`. 

- **Formal Recommendation**: `orders(status, customer_id, amount)`. Cost: 34,391 → 111.361, Examined rows: 240,300 → 500, Output rows: 300 → 300. 
- **Adoption Location**: `orders (Block 2)` accesses via `ref` on `orders(status, customer_id, amount)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(status, customer_id, amount)`. Cost: 34,391 → 111.361, Examined rows: 240,300 → 500, Output rows: 300 → 300, Candidate plan eliminates filesort. 
- **Rationale**: Standard GROUP BY evaluates work changes from filter prefix and grouping keys.

##### SQ13-B B Counterexample

```sql
SELECT d.customer_id
FROM (
  SELECT customer_id, SUM(amount) AS total
  FROM orders
  WHERE status = 'PAID'
  GROUP BY customer_id
  HAVING SUM(amount) > 1000
) AS d
```

Profile: `sq13-shared`. 

- **Added Index**: None. `orders(status)`, `orders(status, amount, customer_id)`, `orders(status, customer_id, amount)` (query shape unsupported in current whole-query model).
- **Component Benchmark**: Incomparable cost. Lacks HAVING selectivity model. 
- **Rationale**: With HAVING, the model lacks selectivity evidence on aggregate outputs in current scope, returning unevaluable.

#### SQ14 Multiple Consumers of a CTE

##### SQ14-A A Positive Case

```sql
WITH tenant_orders AS (
  SELECT id, customer_id, priority, created_at
  FROM orders
  WHERE tenant_id = 1001
)
SELECT id, customer_id
FROM tenant_orders
WHERE priority >= 90
```

Profile: `sq14-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, priority)`. Cost: 44,000 → 30,000, Examined rows: 240,000 → 100,000, Output rows: 10,000 → 10,000, Candidate plan eliminates filesort. 
- **Rationale**: With single consumer, candidates are attributed to the `orders` query block producing data.

##### SQ14-B B Counterexample

```sql
WITH tenant_orders AS (
  SELECT id, customer_id, priority, created_at
  FROM orders
  WHERE tenant_id = 1001
)
SELECT id, customer_id
FROM tenant_orders
WHERE priority >= 90
UNION ALL
SELECT id, customer_id
FROM tenant_orders
WHERE priority < 10
```

Profile: `sq14-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, priority)`. Cost: 88,000 → 60,000, Examined rows: 480,000 → 200,000, Output rows: 20,000 → 20,000, Candidate plan eliminates filesort. 
- **Rationale**: Two CTE consumers; origins tracked separately. Physical indexes deduplicate, while materialization/reuse bills to actual strategy.

<a id="aggregate"></a>

### 2.4 Aggregation, Window Functions & Set Operations (Cases G01–G08)

#### G01 Contiguity of Grouping Keys

A and B use the identical SQL query.

```sql
SELECT customer_id, COUNT(*) AS n
FROM orders
WHERE tenant_id = 1001
GROUP BY customer_id
```

##### G01-A A Positive Case

Profile: `g01-group-contiguous`, existing secondary index: `existing_group_contiguous → orders(tenant_id,customer_id)`. 

- **Added Index**: None. `orders(tenant_id)` (candidate not adopted by model). 
- **Report Candidate Benchmark**: Cost: 19,998.86 → 19,998.86, Examined rows: 99,500 → 99,500, Output rows: 10,000 → 10,000. 
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 19,998.86 → 19,998.86, Examined rows: 99,500 → 99,500, Output rows: 10,000 → 10,000. 
- **Rationale**: With tenant_id fixed to constant, contiguous customer_id ordering supports streaming aggregation without filesort.

##### G01-B B Counterexample

Profile: `g01-group-interrupted`, existing secondary index: `existing_group_interrupted → orders(tenant_id,status,customer_id)`. 

- **Formal Recommendation**: `orders(tenant_id, customer_id)`. Cost: 29,998.86 → 19,994.196, Examined rows: 99,500 → 99,500, Output rows: 10,000 → 10,000. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, customer_id)`. Cost: 29,998.86 → 19,994.196, Examined rows: 99,500 → 99,500, Output rows: 10,000 → 10,000, Candidate plan eliminates filesort. 
- **Rationale**: Unbound intermediate key fragments customer_id across ranges, preventing proof of complete group ordering.

#### G02 Scalar Aggregation on Empty Input

A and B use the identical SQL query.

```sql
SELECT COUNT(*) AS n, SUM(amount) AS total,
       MIN(amount) AS lo, MAX(amount) AS hi
FROM orders
WHERE tenant_id = 1001
```

##### G02-A A Positive Case

Profile: `g02-scalar-nonempty`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, amount)`. Cost: 34,040 → 50.288, Examined rows: 240,000 → 100, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: Non-empty input; index reduces examined rows entering COUNT, SUM, MIN, and MAX.

##### G02-B B Counterexample

Profile: `g02-scalar-empty`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, amount)`. Cost: 34,000 → 12,045.375, Examined rows: 240,000 → 120,000, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: Empty input produces 1 row for scalar aggregation (COUNT is 0, others NULL). Zero input rows does not equal zero output rows.

#### G03 Multiplicity in DISTINCT

A and B use the identical SQL query.

```sql
SELECT DISTINCT customer_id
FROM orders
WHERE tenant_id = 1001
```

##### G03-A A Positive Case

Profile: `g03-distinct-high-ndv`. 

- **Formal Recommendation**: `orders(tenant_id, customer_id)`. Cost: 35,000 → 1,924.313, Examined rows: 240,000 → 9,200, Output rows: 200 → 200. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, customer_id)`. Cost: 35,000 → 1,924.313, Examined rows: 240,000 → 9,200, Output rows: 200 → 200, Candidate plan eliminates filesort. 
- **Rationale**: High distinct customer_id count; de-duplication processes many keys. Index influences read volume and order.

##### G03-B B Counterexample

Profile: `g03-distinct-low-ndv`. 

- **Formal Recommendation**: `orders(tenant_id, customer_id)`. Cost: 35,000 → 1,924.313, Examined rows: 240,000 → 9,200, Output rows: 200 → 200. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, customer_id)`. Cost: 35,000 → 1,924.313, Examined rows: 240,000 → 9,200, Output rows: 200 → 200, Candidate plan eliminates filesort. 
- **Rationale**: Higher multiplicity reduces distinct keys. Model cannot treat DISTINCT as ordinary projection preserving all input rows.

#### G04 UNION vs UNION ALL

##### G04-A A Positive Case

```sql
SELECT customer_id FROM orders WHERE status = 'PAID'
UNION ALL
SELECT customer_id FROM orders WHERE status = 'PENDING'
```

Profile: `g04-shared`. 

- **Formal Recommendation**: `orders(status, customer_id)`. Cost: 68,000 → 181.323, Examined rows: 480,000 → 1,800, Output rows: 2,000 → 2,000. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(status, customer_id)`; `orders (Block 2)` accesses via `ref` on `orders(status, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(status, customer_id)`. Cost: 68,000 → 181.323, Examined rows: 480,000 → 1,800, Output rows: 2,000 → 2,000, Candidate plan eliminates filesort. 
- **Rationale**: UNION ALL retains duplicates across branches; filter indexes reduce input rows to each branch independently.

##### G04-B B Counterexample

```sql
SELECT customer_id FROM orders WHERE status = 'PAID'
UNION
SELECT customer_id FROM orders WHERE status = 'PENDING'
```

Profile: `g04-shared`. 

- **Formal Recommendation**: `orders(status, customer_id)`. Cost: 68,201 → 382.323, Examined rows: 480,000 → 1,800, Output rows: 1,000 → 1,000. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(status, customer_id)`; `orders (Block 2)` accesses via `ref` on `orders(status, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(status, customer_id)`. Cost: 68,201 → 382.323, Examined rows: 480,000 → 1,800, Output rows: 1,000 → 1,000, Candidate plan eliminates filesort. 
- **Rationale**: UNION requires de-duplication across branches; branch filtering savings cannot substitute for de-duplication costs.

#### G05 Branch Top-N vs Global Top-N

##### G05-A A Positive Case

```sql
(SELECT id, created_at FROM orders WHERE status = 'PAID'
 ORDER BY created_at DESC, id DESC LIMIT 20)
UNION ALL
(SELECT id, created_at FROM orders WHERE status = 'PENDING'
 ORDER BY created_at DESC, id DESC LIMIT 20)
```

Profile: `g05-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(status, created_at)`. Cost: 308,000 → 264,077, Examined rows: 480,000 → 240,000, Output rows: 40 → 40, Candidate retains filesort. 
- **Rationale**: Each branch selects top 20 rows according to its local ordering.

##### G05-B B Counterexample

```sql
(SELECT id, created_at FROM orders WHERE status = 'PAID'
 ORDER BY created_at DESC, id DESC LIMIT 20)
UNION ALL
(SELECT id, created_at FROM orders WHERE status = 'PENDING'
 ORDER BY created_at DESC, id DESC LIMIT 20)
ORDER BY created_at DESC, id DESC LIMIT 20
```

Profile: `g05-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(status, created_at)`. Cost: 308,000 → 264,077, Examined rows: 480,000 → 240,000, Output rows: 20 → 20, Candidate retains filesort. 
- **Rationale**: Top-level ORDER BY and LIMIT require global top 20 across combined branches; branch order cannot prove global order.

#### G06 Window Ordering vs Final Output Order

A and B use the identical SQL query.

```sql
SELECT tenant_id, user_id, occurred_at, id,
       ROW_NUMBER() OVER (
         PARTITION BY tenant_id, user_id
         ORDER BY occurred_at DESC, id DESC
       ) AS rn
FROM events
WHERE tenant_id = 1001 AND event_type = 'purchase'
ORDER BY rn, user_id, id
LIMIT 20
```

##### G06-A A Positive Case

Profile: `g06-window-compatible`, existing secondary index: `existing_window_compatible → events(tenant_id,event_type,user_id,occurred_at)`. 

- **Added Index**: None. `events(event_type, tenant_id, occurred_at, user_id)`, `events(event_type, tenant_id)`, `events(event_type, tenant_id, user_id, occurred_at)` (candidate not adopted by model).
- **Report Candidate Benchmark**: Cost: 21.255 → 21.255, Examined rows: 10 → 10, Output rows: 10 → 10. 
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 21.255 → 21.255, Examined rows: 10 → 10, Output rows: 10 → 10. 
- **Rationale**: Index matching window partition and peer order reduces preparation; final ORDER BY rn remains independent requirement.

##### G06-B B Counterexample

Profile: `g06-window-interleaved`, existing secondary index: `existing_window_interleaved → events(tenant_id,event_type,occurred_at,user_id)`. 

- **Added Index**: None. `events(event_type, tenant_id, occurred_at, user_id)`, `events(event_type, tenant_id)`, `events(event_type, tenant_id, user_id, occurred_at)` (candidate not adopted by model).
- **Report Candidate Benchmark**: Cost: 21.255 → 21.255, Examined rows: 10 → 10, Output rows: 10 → 10. 
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 21.255 → 21.255, Examined rows: 10 → 10, Output rows: 10 → 10. 
- **Rationale**: Existing key inserting unbound column breaks window order. Baseline retained; candidates lack adoption evidence.

#### G07 Peer Rows in Window ROWS vs RANGE

A and B use the identical SQL query.

```sql
SELECT id, occurred_at,
       SUM(id) OVER (
         PARTITION BY tenant_id, user_id ORDER BY occurred_at
         ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW
       ) AS rows_sum,
       SUM(id) OVER (
         PARTITION BY tenant_id, user_id ORDER BY occurred_at
         RANGE BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW
       ) AS range_sum
FROM events
WHERE tenant_id = 1001 AND user_id = 2000
ORDER BY occurred_at, id
```

##### G07-A A Positive Case

Profile: `g07-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `events(tenant_id, user_id, occurred_at)`. Cost: 17,695 → 2.857, Examined rows: 100,000 → 16, Output rows: 1 → 1, Candidate retains filesort. 
- **Rationale**: Without peer ordering ties, cumulative window definitions yield identical results. Prefix narrows input; sort retained.

##### G07-B B Counterexample

Profile: `g07-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `events(tenant_id, user_id, occurred_at)`. Cost: 17,695 → 2.857, Examined rows: 100,000 → 16, Output rows: 1 → 1, Candidate retains filesort. 
- **Rationale**: Identical timestamps cause RANGE to include peer groups together while ROWS advances row-by-row. Frame definitions preserved.

#### G08 Support Boundaries for Aggregate Expressions

##### G08-A A Positive Case

```sql
SELECT customer_id, SUM(amount) AS total
FROM orders WHERE tenant_id = 1001
GROUP BY customer_id ORDER BY total DESC
```

Profile: `g08-shared`. 

- **Formal Recommendation**: `orders(tenant_id, amount, customer_id)`. Cost: 34,330 → 350.364, Examined rows: 240,000 → 200, Output rows: 300 → 300. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, amount, customer_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, customer_id, amount)`. Cost: 34,330 → 350.364, Examined rows: 240,000 → 200, Output rows: 300 → 300, Candidate retains filesort. 
- **Rationale**: SUM with projection alias ordering admits cost comparison. Recommended key covers input columns; result sorting remains.

##### G08-B B Counterexample

```sql
SELECT customer_id, SUM(DISTINCT amount) AS total
FROM orders WHERE tenant_id = 1001
GROUP BY customer_id ORDER BY total DESC
```

Profile: `g08-shared`. 

- **Added Index**: None. `orders(tenant_id)`, `orders(tenant_id, amount, customer_id)`, `orders(tenant_id, customer_id, amount)` (query shape unsupported in current whole-query model).
- **Component Benchmark**: Incomparable cost. Lacks DISTINCT aggregate state model. 
- **Rationale**: `SUM(DISTINCT ...)` requires de-duplication state; component model enforces explicit downgrade.

##### G08-wrapped Boundary Case

```sql
SELECT customer_id, COALESCE(SUM(amount),0) AS total FROM orders WHERE tenant_id = 1001 GROUP BY customer_id ORDER BY total DESC
```

Profile: `g08-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Incomparable cost. Requires direct projection of aggregate expressions. 
- **Rationale**: Wrapping SUM in COALESCE exceeds direct aggregate projection boundary.

##### G08-expression-order Boundary Case

```sql
SELECT customer_id, SUM(amount) AS total FROM orders WHERE tenant_id = 1001 GROUP BY customer_id ORDER BY SUM(amount) DESC
```

Profile: `g08-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Incomparable cost. Aggregate ordering must reference projection aliases. 
- **Rationale**: ORDER BY references `SUM(amount)` directly; cost model requires projection aliases for aggregate ordering.

##### G08-having Boundary Case

```sql
SELECT customer_id, SUM(amount) AS total FROM orders WHERE tenant_id = 1001 GROUP BY customer_id HAVING SUM(amount)>1000 ORDER BY total DESC
```

Profile: `g08-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Incomparable cost. Lacks HAVING selectivity model. 
- **Rationale**: HAVING filters on aggregate results; model lacks selectivity estimation capability for post-aggregation filters.

##### G08-nested-distinct Boundary Case

```sql
SELECT d.customer_id FROM (SELECT customer_id, SUM(DISTINCT amount) AS total FROM orders WHERE tenant_id = 1001 GROUP BY customer_id) AS d
```

Profile: `g08-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Incomparable cost. Lacks DISTINCT aggregate state model. 
- **Rationale**: `SUM(DISTINCT amount)` in derived block requires DISTINCT state; capability boundary applies recursively.

<a id="predicate"></a>

### 2.5 Predicates, Data Types & Index Properties (Cases P01–P18)

#### P01 Single-Value IN vs Multi-Value IN Ordering

##### P01-A A Positive Case

```sql
SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status IN ('PAID')
ORDER BY created_at DESC LIMIT 20
```

Profile: `p01-shared`. 

- **Formal Recommendation**: `orders(tenant_id, status, created_at)`. Cost: 74,000 → 37.958, Examined rows: 240,000 → 20, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status, created_at)`. Cost: 74,000 → 37.958, Examined rows: 240,000 → 20, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: Single-value status binds constant prefix; created_at provides uniform ordering.

##### P01-B B Counterexample

```sql
SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status IN ('PAID', 'PENDING')
ORDER BY created_at DESC LIMIT 20
```

Profile: `p01-shared`. 

- **Formal Recommendation**: `orders(tenant_id, status, created_at)`. Cost: 114,000 → 88,071.667, Examined rows: 240,000 → 80,000, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, created_at, status)`. Cost: 114,000 → 110.375, Examined rows: 240,000 → 30, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: Multi-value status creates segmented ranges; concatenating segments breaks global ordering. Status-first key filters first; time-first key enables early stop.

#### P02 Duplicate Values and NULL in IN Lists

##### P02-A A Positive Case

```sql
SELECT id FROM orders
WHERE tenant_id = 7 AND customer_id IN (101, 102)
```

Profile: `p02-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, customer_id)`. Cost: 34,000 → 4,015.292, Examined rows: 240,000 → 40,000, Output rows: 30,000 → 30,000, Candidate plan eliminates filesort. 
- **Rationale**: Two distinct non-null values provide two index lookup targets.

##### P02-B B Counterexample

```sql
SELECT id FROM orders
WHERE tenant_id = 7 AND customer_id IN (101, 101, 102, NULL)
```

Profile: `p02-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, customer_id)`. Cost: 34,000 → 4,015.292, Examined rows: 240,000 → 40,000, Output rows: 30,000 → 30,000, Candidate plan eliminates filesort. 
- **Rationale**: Duplicate 101 and NULL do not expand matching rows where WHERE is TRUE, nor should they inflate probe work.

#### P03 IN Probe Index Dive Threshold

##### P03-A A Positive Case

```sql
SELECT id FROM orders
WHERE tenant_id = 7 AND customer_id IN (101, 102, 103)
  AND created_at >= '2026-01-01 00:00:00'
```

Profile: `p03-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, customer_id, created_at)`. Cost: 34,000 → 4,599.68, Examined rows: 240,000 → 22,500, Output rows: 14,998 → 14,998, Candidate plan eliminates filesort. 
- **Rationale**: 3 distinct values fall below the index dive threshold, using probe statistics.

##### P03-B B Counterexample

```sql
SELECT id FROM orders
WHERE tenant_id = 7 AND customer_id IN (101, 102, 103, 104)
  AND created_at >= '2026-01-01 00:00:00'
```

Profile: `p03-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, customer_id, created_at)`. Cost: 34,000 → 12,264.154, Examined rows: 240,000 → 60,000, Output rows: 19,998 → 19,998, Candidate plan eliminates filesort. 
- **Rationale**: 4 distinct values cross index dive threshold; statistics source switches to table metadata while preserving IN semantics.

#### P04 Literal Prefix LIKE vs Leading Wildcard

##### P04-A A Positive Case

```sql
SELECT id, email FROM customers
WHERE tenant_id = 7 AND email LIKE 'u012%'
```

Profile: `p04-shared`. 

- **Formal Recommendation**: `customers(tenant_id, email)`. Cost: 1,023.75 → 1.2, Examined rows: 10,000 → 1, Output rows: 1 → 1. 
- **Adoption Location**: `customers (Block 1)` accesses via `range` on `customers(tenant_id, email)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(tenant_id, email)`. Cost: 1,023.75 → 1.2, Examined rows: 10,000 → 1, Output rows: 1 → 1, Candidate plan eliminates filesort. 
- **Rationale**: `u012%` provides a literal prefix, bounding a range alongside tenant_id equality.

##### P04-B B Counterexample

```sql
SELECT id, email FROM customers
WHERE tenant_id = 7 AND email LIKE '%012%'
```

Profile: `p04-shared`. 

- **Added Index**: None. `customers(tenant_id, email)` (benefit below recommendation threshold); `customers(tenant_id)` (candidate not adopted by model).
- **Report Candidate Benchmark**: Cost: 1,023.75 → 1,006.5, Examined rows: 10,000 → 10,000, Output rows: 1,111 → 1,111. 
- **Lowest Component Cost Benchmark**: Adopts `customers(tenant_id, email)`. Cost: 1,023.75 → 1,006.5, Examined rows: 10,000 → 10,000, Output rows: 1,111 → 1,111, Candidate plan eliminates filesort. 
- **Rationale**: `%012%` lacks a leading literal prefix; standard email key cannot bound a range, though tenant filtering applies.

#### P05 OR Range De-duplication

##### P05-A A Positive Case

```sql
SELECT id FROM orders
WHERE tenant_id = 7
  AND (priority BETWEEN 0 AND 9 OR priority BETWEEN 90 AND 99)
```

Profile: `p05-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, priority)`. Cost: 34,000 → 4,517.679, Examined rows: 240,000 → 22,258, Output rows: 24,000 → 24,000, Candidate plan eliminates filesort. 
- **Rationale**: Two disjoint ranges on the same column; matches evaluate as the union of intervals.

##### P05-B B Counterexample

```sql
SELECT id FROM orders
WHERE tenant_id = 7
  AND (priority BETWEEN 0 AND 9 OR priority BETWEEN 5 AND 14)
```

Profile: `p05-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, priority)`. Cost: 34,000 → 4,517.679, Examined rows: 240,000 → 22,258, Output rows: 18,000 → 18,000, Candidate plan eliminates filesort. 
- **Rationale**: Overlapping ranges; overlapping values must be counted only once, preventing double counting.

#### P06 Half-Open and Empty Time Intervals

##### P06-A A Positive Case

```sql
SELECT id FROM orders
WHERE tenant_id = 7
  AND created_at >= '2026-01-01 00:00:00'
  AND created_at <  '2026-01-02 00:00:00'
```

Profile: `p06-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, created_at)`. Cost: 34,000 → 14,646.73, Examined rows: 240,000 → 72,000, Output rows: 72,000 → 72,000, Candidate plan eliminates filesort. 
- **Rationale**: Lower bound inclusive, upper bound exclusive; composite key locates a half-open time interval.

##### P06-B B Counterexample

```sql
SELECT id FROM orders
WHERE tenant_id = 7
  AND created_at >= '2026-01-01 00:00:00'
  AND created_at <  '2026-01-01 00:00:00'
```

Profile: `p06-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 0.1 → 0.1, Examined rows: 0 → 0, Output rows: 0 → 0. 
- **Rationale**: Identical start and end points with upper bound exclusive results in an empty interval with 0 matches.

#### P07 NULL-Safe Equality (<=>)

##### P07-A A Positive Case

```sql
SELECT id FROM events
WHERE tenant_id = 7 AND user_id <=> 101
```

Profile: `p07-shared`. 

- **Formal Recommendation**: `events(tenant_id, user_id)`. Cost: 17,693 → 10,043, Examined rows: 100,000 → 100,000, Output rows: 1,000 → 1,000. 
- **Adoption Location**: `events (Block 1)` accesses via `index` on `events(tenant_id, user_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(tenant_id, user_id)`. Cost: 17,693 → 10,043, Examined rows: 100,000 → 100,000, Output rows: 1,000 → 1,000, Candidate plan eliminates filesort. 
- **Rationale**: Standard non-null literal estimates point lookup based on value frequency.

##### P07-B B Counterexample

```sql
SELECT id FROM events
WHERE tenant_id = 7 AND user_id <=> NULL
```

Profile: `p07-shared`. 

- **Formal Recommendation**: `events(tenant_id, user_id)`. Cost: 17,693 → 10,043, Examined rows: 100,000 → 100,000, Output rows: 10,000 → 10,000. 
- **Adoption Location**: `events (Block 1)` accesses via `index` on `events(tenant_id, user_id)`. 
- **Lowest Component Cost Benchmark**: Adopts `events(tenant_id, user_id)`. Cost: 17,693 → 10,043, Examined rows: 100,000 → 100,000, Output rows: 10,000 → 10,000, Candidate plan eliminates filesort. 
- **Rationale**: Literal is NULL; `<=>` matches NULL rows, using the null fraction estimate.

#### P08 NULL in NOT IN Lists

##### P08-A A Positive Case

```sql
SELECT id FROM orders
WHERE tenant_id = 7 AND status NOT IN ('CANCELLED')
```

Profile: `p08-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, status)`. Cost: 34,000 → 12,042.75, Examined rows: 240,000 → 120,000, Output rows: 80,000 → 80,000, Candidate plan eliminates filesort. 
- **Rationale**: Excluding CANCELLED retains other non-null status values.

##### P08-B B Counterexample

```sql
SELECT id FROM orders
WHERE tenant_id = 7 AND status NOT IN ('CANCELLED', NULL)
```

Profile: `p08-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 0.1 → 0.1, Examined rows: 0 → 0, Output rows: 0 → 0. 
- **Rationale**: NULL in NOT IN list causes predicate to evaluate to UNKNOWN/FALSE for all rows, preventing matches.

#### P09 String Columns Compared with Numeric Literals

##### P09-A A Positive Case

```sql
SELECT id FROM customers WHERE email = '123'
```

Profile: `p09-shared`. 

- **Formal Recommendation**: `customers(email)`. Cost: 1,023.75 → 250.875, Examined rows: 10,000 → 2,500, Output rows: 2,500 → 2,500. 
- **Adoption Location**: `customers (Block 1)` accesses via `ref` on `customers(email)`. 
- **Lowest Component Cost Benchmark**: Adopts `customers(email)`. Cost: 1,023.75 → 250.875, Examined rows: 10,000 → 2,500, Output rows: 2,500 → 2,500, Candidate plan eliminates filesort. 
- **Rationale**: String literal follows string comparison semantics, serving as lookup target on email index.

##### P09-B B Counterexample

```sql
SELECT id FROM customers WHERE email = 123
```

Profile: `p09-shared`. 

- **Added Index**: None. `customers(email)` (benefit below recommendation threshold). 
- **Report Candidate Benchmark**: Cost: 1,023.75 → 1,002.5, Examined rows: 10,000 → 10,000, Output rows: 7,500 → 7,500. 
- **Lowest Component Cost Benchmark**: Adopts `customers(email)`. Cost: 1,023.75 → 1,002.5, Examined rows: 10,000 → 10,000, Output rows: 7,500 → 7,500, Candidate plan eliminates filesort. 
- **Rationale**: Numeric literal forces implicit conversion and numeric comparison, breaking index range lookups.

#### P10 Row Value Comparisons and Lexicographical Order

A and B use the identical SQL query.

```sql
SELECT id, created_at FROM orders
WHERE tenant_id = 7
  AND (created_at, id) > ('2026-01-01 00:00:00', 500)
ORDER BY created_at, id LIMIT 20
```

##### P10-A A Positive Case

Profile: `tuple-boundary-without-ties`. 

- **Formal Recommendation**: `orders(tenant_id, created_at)`. Cost: 113,992 → 104,180.25, Examined rows: 240,000 → 240,000, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `index` on `orders(tenant_id, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, created_at, id)`. Cost: 113,992 → 225.501, Examined rows: 240,000 → 61, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: No timestamp ties; tuple order can be verified against independent facts. Scan covers `id` and `created_at`.

##### P10-B B Counterexample

Profile: `tuple-boundary-with-ties`. 

- **Formal Recommendation**: `orders(tenant_id, created_at)`. Cost: 113,992 → 104,180.25, Examined rows: 240,000 → 240,000, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `index` on `orders(tenant_id, created_at)`. 
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, created_at, id)`. Cost: 113,992 → 225.501, Examined rows: 240,000 → 61, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: Identical timestamps; `id` determines boundary ordering. Scalar fallback does not estimate exact tuple range bounds.

#### P11 Nullable Composite Unique Keys

##### P11-A A Positive Case

```sql
SELECT id FROM customers
WHERE tenant_id = 7 AND email = 'u7@example.test'
```

Profile: `p11-shared`, existing secondary index: `existing_unique_email → customers(tenant_id,email)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 0.85 → 0.85, Examined rows: 1 → 1, Output rows: 1 → 1. 
- **Rationale**: Both columns fixed to non-null constants; unique key guarantees at most 1 matching row.

##### P11-B B Counterexample

```sql
SELECT id FROM customers
WHERE tenant_id = 7 AND email IS NULL
```

Profile: `p11-shared`, existing secondary index: `existing_unique_email → customers(tenant_id,email)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 251.5 → 251.5, Examined rows: 2,500 → 2,500, Output rows: 156 → 156. 
- **Rationale**: email is NULL; nullable unique key permits multiple rows with NULLs, invalidating single-row upper bounds.

##### P11-tenant-only Boundary Case

```sql
SELECT id FROM customers WHERE tenant_id = 7
```

Profile: `p11-shared`, existing secondary index: `existing_unique_email → customers(tenant_id,email)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `customers(tenant_id)`. Cost: 251.5 → 250.875, Examined rows: 2,500 → 2,500, Output rows: 2,500 → 2,500, Candidate plan eliminates filesort. 
- **Rationale**: Binding only the first column `tenant_id` of a unique composite key matches multiple customers in the tenant.

#### P12 Index Hints and Baseline

##### P12-A A Positive Case

```sql
SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status = 'PAID'
ORDER BY created_at DESC LIMIT 20
```

Profile: `p12-shared`, existing secondary index: `idx_tenant_status_created → orders(tenant_id,status,created_at)`, `existing_tenant → orders(tenant_id)`. 

- **Added Index**: None. `orders(status, tenant_id, created_at)`, `orders(status, tenant_id)` (candidate not adopted by model). 
- **Report Candidate Benchmark**: Cost: 21.792 → 21.792, Examined rows: 20 → 20, Output rows: 20 → 20. 
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 21.792 → 21.792, Examined rows: 20 → 20, Output rows: 20 → 20. 
- **Rationale**: Without hints, existing ordering key serves baseline; candidate equivalent key must demonstrate marginal benefit.

##### P12-B B Counterexample

```sql
SELECT id, created_at FROM orders IGNORE INDEX (idx_tenant_status_created)
WHERE tenant_id = 7 AND status = 'PAID'
ORDER BY created_at DESC LIMIT 20
```

Profile: `p12-shared`, existing secondary index: `idx_tenant_status_created → orders(tenant_id,status,created_at)`, `existing_tenant → orders(tenant_id)`. 

- **Added Index**: None. Evaluated comparisons involve relaxing constraints on existing indexes.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, created_at, status)`. Cost: 62,000 → 113.375, Examined rows: 120,000 → 60, Output rows: 20 → 20, Candidate plan eliminates filesort. 
- **Rationale**: IGNORE INDEX constrains named existing keys; new keys provide benefit only when adhering to hints and adopted.

#### P13 Explicit Collation and String Statistics

##### P13-A A Positive Case

```sql
SELECT id FROM customers
WHERE email COLLATE utf8mb4_general_ci = 'UserA@example.test'
```

Profile: `p13-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `customers(email)`. Cost: 1,023.75 → 1,004.75, Examined rows: 10,000 → 10,000, Output rows: 1,000 → 1,000, Candidate plan eliminates filesort. 
- **Rationale**: Explicit expression collation matches column declaration; expression mapping follows current fallback.

##### P13-B B Counterexample

```sql
SELECT id FROM customers
WHERE email COLLATE utf8mb4_bin = 'UserA@example.test'
```

Profile: `p13-shared`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `customers(email)`. Cost: 1,023.75 → 1,004.75, Examined rows: 10,000 → 10,000, Output rows: 1,000 → 1,000, Candidate plan eliminates filesort. 
- **Rationale**: Binary collation alters casing rules; histogram comparators on the base column cannot prove expression point lookups.

#### P14 Expressibility of String Prefix Indexes

A and B use the identical SQL query.

```sql
SELECT email FROM customers
WHERE email = 'abcdefgh001@example.test'
```

##### P14-A A Positive Case

Profile: `physical-email-full-key`, existing secondary index: `existing_email → customers(email)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Catalog cannot represent prefix lengths; both scenarios share an identical expressible baseline.
- **Rationale**: Full email key distinguishes full values and provides complete projection coverage.

##### P14-B B Counterexample

Profile: `physical-email-prefix8-key`, existing secondary index: `existing_email → customers(email)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Catalog cannot represent prefix lengths; both scenarios share an identical expressible baseline.
- **Rationale**: Prefix key of length 8 causes prefix collisions and cannot restore the full string without table lookups.

##### P14-prefix-like Boundary Case

```sql
SELECT email FROM customers
WHERE email LIKE 'abcdefgh%'
ORDER BY email
```

Profile: `physical-email-full-key`, existing secondary index: `existing_email → customers(email)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Incomparable cost. Key direction or prefix length of existing index is unknown, preventing sort cost comparison.
- **Rationale**: Literal prefix in LIKE bounds matches; ORDER BY email requires full string order, unevaluable without prefix length.

#### P15 Expressibility of Index Visibility

A and B use the identical SQL query.

```sql
SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status = 'PAID'
ORDER BY created_at DESC LIMIT 20
```

##### P15-A A Positive Case

Profile: `physical-serving-index-visible`, existing secondary index: `idx_tenant_status_created → orders(tenant_id,status,created_at)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Catalog cannot represent per-index visibility; both scenarios share an identical expressible baseline.
- **Rationale**: Visible index belongs to candidate set in fixtures.

##### P15-B B Counterexample

Profile: `physical-serving-index-invisible`, existing secondary index: `idx_tenant_status_created → orders(tenant_id,status,created_at)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Catalog cannot represent per-index visibility; both scenarios share an identical expressible baseline.
- **Rationale**: Invisible indexes are excluded from planner candidate set under default settings.

#### P16 Expressibility of Physical Key Direction

A and B use the identical SQL query.

```sql
SELECT id, created_at, priority FROM orders
WHERE tenant_id = 7
ORDER BY created_at DESC, priority ASC LIMIT 20
```

##### P16-A A Positive Case

Profile: `physical-mixed-direction-key`, existing secondary index: `existing_mixed_key → orders(tenant_id,created_at,priority)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Incomparable cost. Key direction or prefix length of existing index is unknown, preventing sort cost comparison.
- **Rationale**: Independent physical definition of DESC/ASC mixed key satisfies target ordering.

##### P16-B B Counterexample

Profile: `physical-all-ascending-key`, existing secondary index: `existing_mixed_key → orders(tenant_id,created_at,priority)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Incomparable cost. Key direction or prefix length of existing index is unknown, preventing sort cost comparison.
- **Rationale**: Standard ASC key cannot satisfy mixed directions in forward or backward scans.

#### P17 Generated Columns and Automatic Expression Matching

A and B use the identical SQL query.

```sql
SELECT id FROM orders
WHERE tenant_id = 7 AND DATE(created_at) = '2026-01-02'
```

##### P17-A A Positive Case

Profile: `generated-date-defined`, existing secondary index: `existing_generated_date → orders(tenant_id,created_date)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, created_at)`. Cost: 22,000 → 12,035.625, Examined rows: 120,000 → 120,000, Output rows: 12,000 → 12,000, Candidate plan eliminates filesort. 
- **Rationale**: Catalog includes physical created_date generated column; automatic matching of `DATE(created_at)` represents evidence boundary.

##### P17-B B Counterexample

Profile: `generated-date-absent`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Lowest Component Cost Benchmark**: Adopts `orders(tenant_id, created_at)`. Cost: 34,000 → 12,035.625, Examined rows: 240,000 → 120,000, Output rows: 12,000 → 12,000, Candidate plan eliminates filesort. 
- **Rationale**: Removing generated column prevents designs referencing non-existent columns; base column index filters on created_at.

##### P17-direct-column Boundary Case

```sql
SELECT id FROM orders WHERE tenant_id = 7 AND created_date = '2026-01-02'
```

Profile: `generated-date-defined`, existing secondary index: `existing_generated_date → orders(tenant_id,created_date)`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Retains baseline; candidate design does not reduce whole-query cost. Cost: 4,823.7 → 4,823.7, Examined rows: 48,000 → 48,000, Output rows: 48,000 → 48,000. 
- **Rationale**: SQL references physical generated column created_date directly, leveraging existing index on `(tenant_id, created_date)`.

#### P18 Character Encoding and Key Width Validity

A and B use the identical SQL query.

```sql
SELECT id FROM customers WHERE email = 'review@example.test'
```

##### P18-A A Positive Case

Profile: `key-width-single-byte`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Validated character encoding width and maximum key length constraints; did not compare candidate costs. 
- **Rationale**: Single-byte character set upper bound is 1,000 bytes; index validity requires full key length constraints.

##### P18-B B Counterexample

Profile: `key-width-four-byte`. 

- **Formal Recommendation**: Component evaluation only for this scenario.
- **Component Benchmark**: Validated character encoding width and maximum key length constraints; did not compare candidate costs. 
- **Rationale**: utf8mb4 has a declared upper bound of 4,000 bytes. Short observed samples cannot substitute for upper bounds; without full constraint definitions, candidate DDL legality cannot be proven. 

### 2.6 Appendix: Demo Top-N Regressions

```sql
SELECT *
FROM orders
WHERE tenant_id = 1001
  AND status = 'PAID'
  AND DATE(created_at) >= '2026-04-01'
ORDER BY created_at DESC
LIMIT 20;
```

- **Formal Recommendation**: `orders(tenant_id, status, created_at)`. Cost: 14,899 → 96.233, Examined rows: 120,000 → 47, Output rows: 20 → 20. 
- **Adoption Location**: `orders (Block 1)` accesses via `ref` on `orders(tenant_id, status, created_at)`. 
- **Rationale**: `tenant_id` and `status` fix index prefix, allowing backward scan on `created_at`. `DATE(created_at)` evaluates row-by-row until 20 matches are found.

The table below contrasts the filter key `orders(tenant_id, status)` against the ordering key `orders(tenant_id, status, created_at)`.

| Scenario | Filter Key Examined Rows & Cost | Ordering Key Examined Rows & Cost | Outcome |
| --- | --- | --- | --- |
| LIMIT 20 | 6,000 rows, 3,499 | 47 rows, 96.233 | Ordering index avoids filesort; stops after collecting 20 rows. |
| LIMIT 20 OFFSET 400 | 6,000 rows, 3,499 | 970 rows, 220.896 | Ordering index must scan through 400 qualifying rows before emitting. |
| LIMIT 20 OFFSET 9000 | 6,000 rows, 3,499 | 6,000 rows, 900 | Emits 0 rows; must still exhaustively scan the prefix. |
| Extreme OFFSET | 6,000 rows, 3,499 | 6,000 rows, 900 | OFFSET + LIMIT exceeds signed integer bounds; estimated at full scan work. |
| No LIMIT | 6,000 rows, 3,499 | 6,000 rows, 900 | Ordering index eliminates filesort, but must read the entire prefix. |

The suite also verifies two plan boundaries: `ORDER BY created_at DESC, amount ASC` requires a full filesort; between competing candidates, the model selects the cheaper plan.

### 2.7 Reproduction Entry Points

Synthetic test matrix targets MySQL version `8.0.45` under cost model `whole-query-work-v4`. Data contracts, access evidence, component costs, and Agent reports pass offline regressions.

```sh
GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local go test -count=1 \
  ./tests/mysql/indexmatrix ./pkg/mysql/cost ./pkg/mysql/optimizer ./pkg/mysql \
  -run '^(TestIndexRecommendationMatrixData|TestIndexRecommendationReviewAccessEvidence|TestWholeQueryIndexRecommendationMatrix|TestAgentIndexRecommendationMatrix|TestWholeQueryDemoTopNPlans|TestWholeQueryDemoTopNRecommendation|TestInternalWhatIfTopNUsesClassicMySQLSortCost)$'
```

Scenarios and assertions reside in [Legacy Registry](../../../tests/mysql/indexmatrix/cases.go), [Extension Registry](../../../tests/mysql/indexmatrix/review_cases.go), [Methodology](#part-1-qualification-methodology-assertions--data-contracts), [Component Harness](../../../pkg/mysql/optimizer/index_matrix_test.go), [Agent Harness](../../../pkg/mysql/agent_index_matrix_test.go), and [Demo Regressions](../../../pkg/mysql/optimizer/global_cost_topn_test.go). 


---

## Part 3: Live MySQL 8.0/8.4 Qualification Protocol (Live Qualification SOP)

Validates offline matrix recommendations, missed opportunities, redundant indexes, and cost anomalies against real Oracle MySQL instances and physical InnoDB secondary indexes. Every empirical finding must trace back to original SQL text, deterministic synthetic row sets, actual created indexes, native MySQL execution plans, and runtime execution metrics.

### 3.1 Task Scope & Read-Only Preflights

1. **Authentication Safety**: Connect exclusively to authorized test instances using socket connections or pre-verified host/ports. Passwords injected through ephemeral environment secrets; credentials and server hostnames are strictly excluded from commit artifacts.
2. **Read-Only Preflight Audits**: Prior to schema creation, verify target instance identity, available disk headroom, and absence of external production workloads:

```sql
SELECT VERSION(), @@version_comment, @@port, DATABASE(),
       @@read_only, @@super_read_only, @@sql_mode, @@time_zone,
       @@character_set_connection, @@collation_connection,
       @@lower_case_table_names, @@innodb_page_size, @@optimizer_switch,
       @@eq_range_index_dive_limit, @@innodb_buffer_pool_size, @@performance_schema;
SHOW ENGINES;
EXPLAIN FORMAT=JSON SELECT 1;
EXPLAIN FORMAT=TREE SELECT 1;
EXPLAIN ANALYZE SELECT 1;
```

The version, format, and iterator fields of `EXPLAIN ANALYZE` depend on the target server. Refer to [MySQL EXPLAIN Documentation](https://dev.mysql.com/doc/refman/8.0/en/explain.html). 

3. **Ephemeral Schema Isolation**: Experimental schemas follow strict naming `sgy_ixlab_<runid>_<slot>`. All table creation, synthetic loading, index additions/drops, and teardown operations are restricted solely to this schema. Multi-statement execution is disabled in the connection pool.
4. **Execution Timeouts**: Serial execution strictly enforced. SELECT queries enforce a 20-second client timeout and server `max_execution_time=10000` (10s). DDL operations enforce a 120-second client timeout and `lock_wait_timeout=5`. Global variables, replication configurations, and existing objects are left unmodified. 

### 3.2 Deterministic Row Generation & Data Loading

Data generation imports registered fixtures from `tests/mysql/indexmatrix`. Tables are created with `ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`.
- Rows are batch-inserted (200–1,000 rows/batch) in primary key order.
- Secondary indexes are populated following base row loading.
- Real statistics are refreshed using `ANALYZE NO_WRITE_TO_BINLOG TABLE`.

### 3.3 Evaluation Profiles & Execution Order

| Design | Definition |
|---|---|
| **$B_0$** | Baseline schema and existing indexes under original SQL and session settings. |
| **$R$** | Baseline $B_0$ plus actual recommendations emitted in the public analysis report. |
| **$L$** | Baseline $B_0$ plus lowest-cost component candidate indexes from offline benchmarking. |
| **$C$** | Baseline $B_0$ plus manual counter-candidates or modified physical index attributes. |
| **$F$** | Diagnostic forced path or session-level override (e.g. optimizer hints, optimizer_switch toggles). |

Each physical experiment isolates candidate keys to dedicated schemas. Mutually exclusive indexes are evaluated in separate schemas. When comparing B0, R, and C, queries use identical table names routed via default connection schemas. P12 preserves existing index names specified in query hints. P15 visibility and P16 direction variants run in isolated catalogs. 

Each scenario executes in the following sequence: 

1. **Native Plan Estimates**: Collect `EXPLAIN FORMAT=JSON` and `EXPLAIN FORMAT=TREE` across B0, R, L, and C. Recursively record accessed tables, aliases, blocks, key parts, access types, ref conditions, sorting, table lookups, and join strategies. 
2. **Execution Plans & Metrics**: Run `EXPLAIN ANALYZE` to gather `actual rows`, `loops`, first/last row timing, sort inputs, and inner probe work per iterator. Separately execute the original SELECT to verify client latency and checksums. 
3. **Semantic Verification**: Verifies duplicate handling, types, and NULL semantics. Computes order-aware and NULL-aware checksums (SHA-256) across results. Verifies independent facts (such as P07 NULL row counts, SQ04 result sets, and J06 unmatched outer rows). 
4. **Replicated Benchmarks**: Conducts at least 3 warmup runs followed by 5 alternating ABBA/BAAB sample epochs (10 recorded runs per arm). Measures client end-to-end p50/p95. Collects Performance Schema events (`TIMER_WAIT`, `ROWS_EXAMINED`, `ROWS_SENT`) and session handler delta counters. 
5. **Product vs Native Plan Analysis**: Recreates `mysql.NewAgent` on the real schema, invokes `Agent.Analyze`, and validates emitted recommendations against native EXPLAIN choices. 

Refer to [MySQL EXPLAIN Output](https://dev.mysql.com/doc/refman/8.0/en/explain-output.html) and [Performance Schema Statement Tables](https://dev.mysql.com/doc/refman/8.0/en/performance-schema-statement-tables.html). 

### 3.4 Physical Secondary Index Inventory for Focus Cases

The table below enumerates physical non-unique B-tree secondary indexes for focus test cases, unless explicitly noted otherwise. Baseline $B_0$ and control groups are maintained across all comparisons. Judgments are experimental hypotheses subject to verification:

| Case | Required Physical Designs | Native Verification Scope & Planned Verdict |
| --- | --- | --- |
| 01-common, 01-rare, 08-front, 08-back | B0, plus `orders(tenant_id,status,created_at)` vs `orders(tenant_id,status,priority)` | Contrasts ordering early-stop vs range-filtering. Case 08 pairs evaluate hits at row 20 vs 75,020. |
| 02-early, 02-at-boundary, 02-beyond, 03-full, 04-stream | B0, respective R, plus filter-only control `orders(tenant_id,status)` | Validates early stopping at LIMIT, OFFSET consumption, and sort elimination. |
| 03-mixed, 04-blocking | 03-mixed compares B0, filter key, ASC key, and DESC/ASC key. 04-blocking compares functional expression key | Verifies mixed order direction handling and expression-based index validation. |
| 11-present, 12-complete, P01-A / B | Tests existing index deduplication. P01 compares order-providing vs equality-only keys on IN | Asserts refusal of redundant indexes. Verifies multi-value IN index dive behavior. |
| 13-bound / unbound, 15-low / high, 18 three cases | 13 compares prefix bounds. 15 tests selectivity shifts. 18 tests NULL semantics | Verifies driver reversal on selectivity change and NULL comparison safety. |
| J03-B, J04-A | B0, R, plus key ordering variant on customers | Verifies 4-table join fanout and prefix key ordering effects on join choice. |
| J06-A / B | B0, combinations of customer, order, and item indexes | Asserts filter placement in nested OUTER and INNER joins. |
| J07-A / B, J07-detail-order | B0, order and detail index combinations | Checks sort attribution across joins and Top-N early stopping. |
| J08-A / B | B0, R, and ordering variants | Verifies row examination when JOIN results are constrained by LIMIT. |
| J10-A / B | B0, event index variants | Verifies index attribution across two aliases of the same table in self-joins. |
| J12-A / B | B0, customer and order indexes | Non-equi outer join verification; records native NLJ/Hash join paths. |
| SQ01-A / B, SQ02-A / B | SQ01 tests order correlation keys. SQ02 tests inner covering keys | Verifies EXISTS and NOT EXISTS semijoin transformations and probe paths. |
| SQ04-A / B | B0, `events(user_id)` | A returns 5,000 rows, B returns 0. Records NULL-aware subquery evaluation. |
| SQ08-A / B | B0, R, and composite order keys | Verifies interaction between correlated scalar Top-1 and whole-query ordering. |
| SQ09-A / B | B0, combinations of item, customer, and order keys | Motivating benchmark. Verifies nested 2-level EXISTS with and without detail keys. |
| SQ13-A / B, G08-A / B and 4 G08 boundaries | SQ13 and G08 aggregate candidate variants | Verifies that queries with HAVING and DISTINCT aggregate expressions downgrade safely. |
| G05-A / B, G06-A / B | G05 tests branch vs global Top-N. G06 tests window function ordering keys | Asserts window function internal sorting reduction and Top-N branch behavior. |
| P07-A / B, P10-A / B | P07 evaluates null-safe equality (<=>). P10 tests row-value comparisons | Verifies NULL-safe equality multi-key matching and row-value tuple lookups. |
| P12-A / B | Fixed existing index with query hints | Confirms recommendations obey query hints and separates index benefits from hint removal. |
| P14-A / B, P15-A / B, P16-A / B | Prefix index, index visibility, and mixed key direction variants | Evaluates prefix length collisions, invisible index isolation, and mixed-direction index scans. |
| P17-A / B / direct-column | Stored generated columns vs date expressions | Verifies automatic generated column expression matching vs half-open range rewrites. |

Optional diagnostic groups include functional expression keys (`14-wrapped`, `SQ10-B`). Refer to [MySQL CREATE INDEX](https://dev.mysql.com/doc/refman/8.0/en/create-index.html) and [Generated Column Index Optimizations](https://dev.mysql.com/doc/refman/8.0/en/generated-column-index-optimizations.html). 

### 3.5 Batched Execution & Qualification Protocol

- **Phase 0: End-to-End Smoke Test**: Runs `02-early`, `11-present`, `P01-B`. Verifies schema creation, data consistency, candidate existence, native plan correlation, checksum invariance, timing repeatability, and zero residue on teardown.
- **Phase 1: Priority Focus Qualification**: Runs `P01-A/B, SQ08-A/B, SQ09-A/B, J10-A/B, P10-A/B, J12-A/B, SQ04-A/B, P12-A/B`, followed by remaining Section 3.4 focus scenarios. Gathers native estimates and single-run validations before multi-sample timing.
- **Phase 2: Full Matrix Qualification**: Evaluates all 155 registered scenario IDs. Exports $B_0$ and $L$ from the test registry, takes $R$ from offline results, and records $R_{\text{live}}$ from live Agent execution. Re-used physical keys are created once across combinations.
- **Large Results & Heavy Queries**: For broad queries (e.g. `J11-B`, `J12-B`), tests run bounded `EXPLAIN ANALYZE` first. Client consumption is strictly capped at 1,000,000 rows or 1 GiB. Incomplete runs are recorded as `BUDGET_EXCEEDED`.
- Demo appendix data uses synthetic statistics. Scenarios 02, 03, and 04 provide reproducible primary Top-N conclusions. 

### 3.6 Standard Live Qualification Verdicts

| Verdict | Evaluation Criteria |
|---|---|
| `CONFIRMED_BETTER` | Results identical across designs; engine naturally adopts candidate path. Paired warm p50 improves by $\ge 10\%$; p95 exhibits no repeatable degradation; work reduction accounts for speedup. |
| `CONFIRMED_MISSED` | Candidate satisfies `CONFIRMED_BETTER`, but $B_0$ report failed to recommend $C$ (identifies candidate generation or combination search omissions). |
| `ACCESS_ONLY` | Verified physical benefits (covering index, reduced handler reads, eliminated sort), but runtime delta is insignificant or noisy. |
| `FORCED_ONLY` | Candidate wins only under forced hints or session switch intervention; natural plan chooses otherwise. |
| `EQUIVALENT_OR_NO_GAIN` | Results identical; stable paired benchmarks show no material benefit. |
| `NATIVE_CONTRADICTS_MODEL` | Valid catalog and semantics, but native engine plan adoption, key prefix usage, or direction contradicts model predictions. |
| `SEMANTIC_MISMATCH` / `UNSUPPORTED` / `BUDGET_EXCEEDED` | Captures semantic checksum failure, engine error, or budget exhaustion with minimal reproducer. |

The 10% threshold is an experimental significance bar, distinct from production recommendation thresholds. Outliers are preserved in raw sample recordings. 

### 3.7 Deliverables & Ephemeral Cleanup Protocol

Verification artifacts are archived in ephemeral run directories containing `run.json`, `manifest.json`, `summary.csv`, sanitized DDL snapshots, baseline facts, native plans, execution metrics, checksums, and cleanup proofs:

```text
case_id,profile,design_id,query_variant,version,adviser_recommended,
native_plan_digest,adopted_index_by_alias,rows_examined,output_rows,
checksum,semantic_equal,sort_input,loops,p50_ms,p95_ms,successful_samples,
native_cost,internal_cost,verdict,reason,evidence_path
```

The final qualification report tallies $B_0/R/C$ comparisons, noting plan choices, examined rows, and wall-clock times under identical versions and profiles.

Every schema creation is immediately registered for teardown in reverse chronological order. Cleanup executes explicit `DROP DATABASE` operations, followed by an independent catalog audit querying `information_schema.SCHEMATA` and `TABLES` to confirm zero remaining objects.

### Appendix A. Synthetic Fixture Exporter

The following exporter runs as a local Go test process, invoking the deterministic fixture generator to produce `manifest.json` and row sets:

Execute `work=$(mktemp -d)` from the repository root, save the following Go test into `$work/export_test.go`, and run the exporter:

```go
package indexmatrix

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type liveExportColumn struct {
	Name, Type, Charset, Collation, GeneratedExpression string
	Nullable                                             bool
}

type liveExportIndex struct {
	Name, KeyPartsSQL string
	Unique, Visible   bool
}

type liveExportTable struct {
	Name, RowsFile string
	ExpectedRows   int64
	Columns        []liveExportColumn
	Indexes        []liveExportIndex
}

func TestIndexRecommendationLiveExport(t *testing.T) {
	dir, id := os.Getenv("INDEX_LIVE_EXPORT_DIR"), os.Getenv("INDEX_LIVE_CASE")
	if !filepath.IsAbs(dir) || id == "" {
		t.Fatal("set an absolute INDEX_LIVE_EXPORT_DIR and INDEX_LIVE_CASE")
	}
	es, err := os.ReadDir(dir)
	if err != nil || len(es) != 0 {
		t.Fatalf("output directory must exist and be empty: %v", err)
	}
	all := append(Cases(), reviewCases()...)
	if len(all) != 155 {
		t.Fatalf("registry changed: found %d scenarios", len(all))
	}
	if id == "registry" {
		liveWriteJSON(t, filepath.Join(dir, "registry.json"), all)
		return
	}
	i := slices.IndexFunc(all, func(s Scenario) bool { return s.ID == id })
	if i < 0 {
		t.Fatalf("no exact scenario ID %q", id)
	}
	s := all[i]
	m := struct {
		Scenario Scenario
		Facts    any
		Tables   []liveExportTable
	}{Scenario: s}
	if s.Review == nil {
		m.Facts = DataFacts(s)
	} else {
		m.Facts, err = CountReviewFacts(s)
		if err != nil {
			t.Fatal(err)
		}
	}

	p := scenarioProfile(s)
	for _, raw := range tables {
		if !slices.Contains(s.Tables, raw.name) {
			continue
		}
		tp := p
		if s.Review != nil {
			tp = p.forReviewTable(raw)
		}
		shape := reviewTable(raw, tp)
		meta := liveExportTable{
			Name: shape.name, RowsFile: shape.name + ".jsonl", ExpectedRows: tp.rows(shape),
			Indexes: []liveExportIndex{{Name: "PRIMARY", KeyPartsSQL: "id", Unique: true, Visible: true}},
		}
		for _, c := range shape.columns {
			col := liveExportColumn{Name: c.name, Type: c.typ, Nullable: c.nullable}
			switch c.typ {
			case "varchar", "text":
				if c.typ == "varchar" {
					col.Type = fmt.Sprintf("varchar(%d)", c.chars)
				}
				col.Charset, col.Collation = "utf8mb4", "utf8mb4_bin"
			case "decimal":
				col.Type = "decimal(12,2)"
			}
			if s.Review != nil && s.Review.Group == "P13" && c.name == "email" {
				col.Collation = "utf8mb4_general_ci"
			}
			if s.ID == "P18-A" && c.name == "email" {
				col.Charset, col.Collation = "latin1", "latin1_bin"
			}
			if c.name == "created_date" {
				col.GeneratedExpression = "DATE(created_at)"
			}
			meta.Columns = append(meta.Columns, col)
		}
		if cols := p.index(raw); len(cols) > 0 {
			meta.Indexes = append(meta.Indexes, liveExportIndex{
				Name: "existing_" + strings.Join(cols, "_"),
				KeyPartsSQL: strings.Join(cols, ","), Visible: true,
			})
		}
		for _, idx := range p.reviewIndexes(raw.name) {
			x := liveExportIndex{Name: idx.name, KeyPartsSQL: idx.columns, Unique: idx.unique, Visible: true}
			switch {
			case id == "P14-B" && idx.name == "existing_email":
				x.KeyPartsSQL = "email(8)"
			case id == "P15-B" && idx.name == "idx_tenant_status_created":
				x.Visible = false
			case id == "P16-A" && idx.name == "existing_mixed_key":
				x.KeyPartsSQL = "tenant_id,created_at DESC,priority ASC"
			}
			meta.Indexes = append(meta.Indexes, x)
		}
		liveWriteRows(t, dir, meta, shape, tp)
		m.Tables = append(m.Tables, meta)
	}
	if len(m.Tables) != len(s.Tables) {
		t.Fatalf("manifest relation mismatch: %v", s.Tables)
	}
	liveWriteJSON(t, filepath.Join(dir, "manifest.json"), m)
}

func liveWriteRows(t *testing.T, dir string, meta liveExportTable, shape table, p profile) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, meta.RowsFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := bufio.NewWriterSize(f, 1<<20)
	enc := json.NewEncoder(w)
	for i := int64(0); i < meta.ExpectedRows; i++ {
		r := synthRow(shape, p, i)
		if len(r) != len(meta.Columns) {
			t.Fatalf("%s: row %d has %d values, want %d", meta.Name, i, len(r), len(meta.Columns))
		}
		for j, c := range meta.Columns {
			if c.Type == "datetime" && r[j] != nil {
				sec, ok := r[j].(int64)
				if !ok {
					t.Fatalf("unexpected datetime representation for %s.%s", meta.Name, c.Name)
				}
				r[j] = time.Unix(sec, 0).UTC().Format(time.DateTime)
			}
		}
		if err := enc.Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func liveWriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}
```

```sh
# $work is the temporary directory holding export_test.go
python3 - "$work" <<'PY'
import json
import sys
from pathlib import Path

work = Path(sys.argv[1]).resolve()
source = Path("tests/mysql/indexmatrix/data_test.go").resolve()
exporter = work / "export_test.go"
assert source.is_file() and exporter.is_file()
(work / "overlay.json").write_text(
    json.dumps({"Replace": {str(source): str(exporter)}}),
    encoding="utf-8",
)
PY

for case_id in registry P01-B; do
  out="$work/$case_id"
  mkdir "$out" || exit 1
  INDEX_LIVE_CASE="$case_id" INDEX_LIVE_EXPORT_DIR="$out" \
    go test -overlay "$work/overlay.json" ./tests/mysql/indexmatrix \
    -run '^TestIndexRecommendationLiveExport$' -count=1 || exit 1
done
```

When loading `manifest.json`, `Columns` generate column DDL in sequence. Non-empty `GeneratedExpression` uses `GENERATED ALWAYS AS (...) STORED`. `Indexes` maps `PRIMARY` to `PRIMARY KEY (...)`, and secondary keys to `UNIQUE KEY` or `KEY`, appending `INVISIBLE` when `Visible=false`. 

To run additional cases, substitute `P01-B` with target case IDs. Multi-scenario runs execute serially, releasing disk space upon teardown. 

### Smoke Test Example: P01-B

Execution exports P01-B, creates three isolated schemas, loads identical `orders.jsonl` row sets, builds indexes, gathers plans, benchmarks latencies, and tears down schemas: 

```sql
-- Connection R
CREATE INDEX ix_topn_trial ON orders (tenant_id, status, created_at);
ANALYZE NO_WRITE_TO_BINLOG TABLE orders;

-- Connection C
CREATE INDEX ix_topn_trial ON orders (tenant_id, created_at, status);
ANALYZE NO_WRITE_TO_BINLOG TABLE orders;
```

B0, R, and C use identical session settings. Switches (`optimizer_switch`) preserve preflight recorded defaults. 

```sql
SET SESSION time_zone = '+00:00';
SET SESSION max_execution_time = 10000;
SET SESSION lock_wait_timeout = 5;
SET SESSION information_schema_stats_expiry = 0;

EXPLAIN FORMAT=JSON
SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status IN ('PAID', 'PENDING')
ORDER BY created_at DESC LIMIT 20;

EXPLAIN ANALYZE
SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status IN ('PAID', 'PENDING')
ORDER BY created_at DESC LIMIT 20;
```

The benchmark compares 20-row ordered checksums across all three arms. Native plans identify indexes via `schema + key name + physical key parts` to distinguish identically named indexes across isolated schemas. 
