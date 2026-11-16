# Comparison of PostgreSQL and MySQL Index Recommendation Mechanisms

This document systematically analyzes the architectural and algorithmic differences between **PostgreSQL** and **MySQL** in `sql-gunyu`, focusing on **candidate index design, global combination search algorithms, what-if cost evaluation, and statistics utilization**.

---

## Table of Contents

- [1. Architectural Philosophy and Comparison Matrix](#1-architectural-philosophy-and-comparison-matrix)
- [2. Storage Engine & Physical Index Differences](#2-storage-engine--physical-index-differences)
  - [Heap Table vs. Clustered Index](#heap-table-vs-clustered-index)
  - [INCLUDE Covering Columns vs. Composite Key Extension](#include-covering-columns-vs-composite-key-extension)
- [3. Single-Table Candidate Index Design & Key Ordering](#3-single-table-candidate-index-design--key-ordering)
  - [PostgreSQL: NDV-Based Stable Hierarchical Ordering](#postgresql-ndv-based-stable-hierarchical-ordering)
  - [MySQL: DB2/DTA-Inspired ESR vs. ERS Mode Competition](#mysql-db2dta-inspired-esr-vs-ers-mode-competition)
- [4. Global Combination Search Mechanisms (Deep Dive)](#4-global-combination-search-mechanisms-deep-dive)
  - [Execution Medium & Network Roundtrip Costs](#execution-medium--network-roundtrip-costs)
  - [Search Algorithms & Design Space Exploration](#search-algorithms--design-space-exploration)
  - [Synergy Detection Across Multi-Table JOINs](#synergy-detection-across-multi-table-joins)
  - [Design Memoization, Pruning, and Verification](#design-memoization-pruning-and-verification)
- [5. What-If Cost Simulation & Verification](#5-what-if-cost-simulation--verification)
  - [PostgreSQL: Native HypoPG Sandboxing](#postgresql-native-hypopg-sandboxing)
  - [MySQL: Internal Cost Model In-Memory Simulation](#mysql-internal-cost-model-in-memory-simulation)
- [6. Statistics Collection & Physical Boundary Defenses](#6-statistics-collection--physical-boundary-defenses)
  - [Statistics Ingestion Comparison](#statistics-ingestion-comparison)
  - [Physical Validity and Safety Boundaries](#physical-validity-and-safety-boundaries)
- [7. Summary & Architectural Takeaways](#7-summary--architectural-takeaways)

---

## 1. Architectural Philosophy and Comparison Matrix

In `sql-gunyu`, the optimizer implementations for PostgreSQL and MySQL reflect distinct engineering and architectural priorities:

* **PostgreSQL Implementation**: Follows a **"canonical kernel-driven"** philosophy. Strictly adhering to relational semantics, it exploits modern PostgreSQL physical capabilities (such as `INCLUDE` non-key columns) and delegates what-if cost verification directly to the connected PostgreSQL instance via the **Native HypoPG** extension, prioritizing high recommendation fidelity and zero plan-drift false positives.
* **MySQL Implementation**: Follows a **"comprehensive search with high-precision simulation"** philosophy. Designed around InnoDB clustered index characteristics and secondary index lookup penalties, it incorporates industrial tuning advisor principles (inspired by DB2 and SQL Server DTA) and utilizes a purely in-memory **Internal Cost Model** to exhaustively explore multi-table global combinations without database I/O.

| Dimension | PostgreSQL Index Recommendation | MySQL Index Recommendation |
| :--- | :--- | :--- |
| **Storage Architecture** | **Heap Table**; data rows are unordered; primary and secondary indexes store block/tuple pointers (`ctid`) | **InnoDB Clustered Index**; table data is organized as a primary key B+Tree; secondary index leaves store PK values |
| **Covering Index Mechanism** | **Native `INCLUDE (col...)`**; payload columns reside on leaf pages without participating in B-Tree key comparisons | **No non-key INCLUDE**; covering columns must be appended to the composite index key parts |
| **Primary Key Filtering** | Primary key columns may still participate in secondary composite index designs | If all filter predicates are on PK columns, **recommendation is terminated** (`PRIMARY_KEY_ALREADY_SERVES`) |
| **Single-Table Key Ordering** | **`Equality (NDV High-to-Low) -> Range -> Order -> Include`** | **`ESR` (Sort first, avoids filesort) vs. `ERS` (Range first, minimizes rows) competition** |
| **Multiple Range Predicates** | Single canonical range ordering mapped from query semantics | Up to 3 bounded range-leading candidate variants (`maxRangeLeadingAlternatives`) |
| **Global Combination Search** | **Bounded Pairwise Evaluation (`evaluatePairs`)**; tests individual candidates and top 2 dual-index pairs | **Dynamic Dual-Mode: Exhaustive DFS ($\le 8$ candidates) + Marginal-Gain Greedy ($> 8$ candidates)** |
| **Search Exploration Budget** | Up to 8 candidates (hard ceiling of 32); combination budget defaults to 2 pairs | Up to **4096 physical design evaluations**; maximum 3 new indexes per table |
| **Synergy Detection** | Evaluates adjacent pairs in list order | **Pair Seeds Strategy**: proactively discovers complementary pairs ($1+1 > 0$) as greedy search bases |
| **Design State Caching** | Not required due to bounded SQL roundtrips | **Fingerprint-keyed Memoization** (`memo[fingerprint]`) preventing redundant optimizer invocations |
| **Pruning Verification** | Relies on the native plan's `UsedHypotheticalSuggestionIDs` | **Pruning Re-evaluation**: strips unused candidates from the best scenario and re-runs evaluation |
| **What-if Engine** | **Dedicated session executing `hypopg` extension**; costs are calculated directly by the PostgreSQL planner | **Pure in-memory simulation**; custom Go-based MySQL 8.0 physical operator cost calculator |
| **Dialect Compatibility** | Natively supports `ASC/DESC` and `NULLS FIRST/LAST` across PG 16/17 | Distinguishes MySQL 5.7 (syntactic DESC ignored) from 8.0+ (true descending index support) |
| **Physical Size Constraints** | Uses `avg_width` to enforce 8 KiB page tuple width limits; max 32 key and INCLUDE columns | Enforces 16 columns max per index; respects InnoDB 767 / 3072 byte prefix length limits |

---

## 2. Storage Engine & Physical Index Differences

### Heap Table vs. Clustered Index

- **PostgreSQL (Unordered Heap Tables)**:
  - Rows are stored in heap pages identified by `ctid` (page block and tuple offset).
  - The primary key is physically a standard unique B-Tree index pointing to heap `ctid`s.
  - **Implication**: Even when a query filters on primary key columns, high-frequency queries combining additional predicates benefit from a secondary composite index. The primary key does not monopolize index access paths.
- **MySQL (InnoDB Clustered Index)**:
  - Table data is physically ordered as the primary key B+Tree.
  - Secondary index leaves do not hold physical disk pointers; they hold the primary key values. Accessing non-indexed columns through a secondary index requires an expensive secondary lookup (Bookmark Lookup).
  - **Implication**: In [`allColumnsPK`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/rule_index_new.go#L59), when all conjunct filter columns are already satisfied by primary key columns, the engine emits `PRIMARY_KEY_ALREADY_SERVES` and **halts secondary index generation**, preventing redundant index recommendations on tables already served by clustered lookups.

### INCLUDE Covering Columns vs. Composite Key Extension

- **PostgreSQL: Native `INCLUDE` Clause (Index-Only Scan)**
  - Source: [`buildInclude`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/optimizer/index.go#L353-L379)
  - PostgreSQL 11+ supports appending non-key payload columns to index definitions:
    ```sql
    CREATE INDEX idx_orders_customer ON public.orders USING btree (customer_id, created_at) INCLUDE (status, total_amount);
    ```
  - **Advantages**:
    - `customer_id` and `created_at` participate in B-Tree tree-branch navigation and ordering.
    - `status` and `total_amount` are stored solely on leaf pages as payload, avoiding branch fanout bloat and bypassing B-Tree operator class (Opclass) comparison restrictions.
    - Working in concert with the visibility map (`AllVisiblePages`), this enables Index-Only Scans without reading heap pages.
- **MySQL: Composite Key Expansion**
  - MySQL InnoDB lacks support for non-key `INCLUDE` columns.
  - Achieving a covering index requires appending projection columns directly to the index key parts (`(col1, col2, proj1, proj2)`), which enlarges internal branch nodes, or relying on primary key columns implicitly present in the leaf nodes.

---

## 3. Single-Table Candidate Index Design & Key Ordering

### PostgreSQL: NDV-Based Stable Hierarchical Ordering

PostgreSQL index candidate generation strictly follows canonical relational query hierarchy:

```text
[Equality Predicates] ──► [Range Predicates] ──► [Ordering (ORDER BY)] ──► [Covering Columns (INCLUDE)]
          │
  Ordered by NDV (High to Low)
```

- **NDV-Driven Key Ordering (High-to-Low)**:
  - Source: [`stableEqualityColumns`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/optimizer/index.go#L304-L337)
  - Ingests `pg_stats.n_distinct` metadata.
  - Regardless of the lexical order in the SQL query text, all equality filter columns are sorted **from highest distinct values (NDV) to lowest**. Columns with greater selectivity appear earliest in the composite index, narrowing down candidate row ranges immediately.
  - Ties or unavailable NDVs fallback to normalized column name sorting, guaranteeing absolute determinism across evaluations.
- **Range and Ordering Key Concatenation**:
  - Range columns follow equality keys (because a B-Tree range scan prevents subsequent columns from being used for point lookups).
  - Order columns preserve exact SQL ordering direction (`ASC` / `DESC`) and null placement (`NULLS FIRST` / `NULLS LAST`), avoiding runtime `Sort` nodes.

### MySQL: DB2/DTA-Inspired ESR vs. ERS Mode Competition

MySQL candidate generation introduces an adversarial dual-mode pattern inspired by industrial database tuning advisors (such as DB2 Universal Database and Microsoft SQL Server DTA):

- Source: [`candidateIndexesForConjunct`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/rule_index_new.go#L34-L100)
- **Two Competitive Archetypes**:
  1. **`ESR` (Equality -> Sort/Group -> Range)**:
     - Places order columns immediately after equality columns, before range columns.
     - **Objective**: Eliminates MySQL's expensive `Using filesort`. In latency-sensitive OLTP environments, CPU and memory overhead from filesort often outweighs scanning a modest number of additional rows.
  2. **`ERS` (Equality -> Range -> Sort/Group)**:
     - Places range columns before sort columns.
     - **Objective**: Maximizes index predicate filtering power to drastically minimize bookmark lookups (secondary table row fetches), providing substantial gains in batch and OLAP workloads.
- **Fast Cost Arbitration**:
  - The engine generates both ESR and ERS variants, immediately estimating their relative cost via [`estimateCandidateIndex`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/rule_index_new.go#L93-L99) to prune inferior layouts before global search.
- **Multiple Range Alternatives**:
  - When multiple range predicates exist (e.g. `age > 20 AND salary BETWEEN 1000 AND 5000`), MySQL generates up to 3 bounded leading-range variants (`maxRangeLeadingAlternatives = 3`), delegating the final access path selection to the whole-query cost model.

---

## 4. Global Combination Search Mechanisms (Deep Dive)

When multi-table JOINs, subqueries, or composite predicates yield multiple candidate indexes, selecting the globally optimal set requires combination search. The two dialects employ contrasting search architectures.

### Execution Medium & Network Roundtrip Costs

- **PostgreSQL: Physical Session Roundtrips via HypoPG**
  - Evaluating candidate sets requires issuing native commands to PostgreSQL:
    1. `session.Reset()`: Clears previously injected hypothetical indexes;
    2. `session.CreateIndex(...)`: Calls `hypopg_create_index()` per candidate;
    3. `session.Explain(...)`: Executes `EXPLAIN (FORMAT JSON, ...)` on the query.
  - **Safety Boundaries**: To prevent connection pool contention and database lock overhead during production audits, strict budget ceilings are enforced:
    - Candidate limit: [`defaultCandidateLimit = 8`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L22) (hard ceiling of 32);
    - Combination limit: [`defaultCombinationLimit = 2`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L24) (defaults to testing only top 2 candidate pairs);
    - If budgets are reached, execution halts cleanly and reports [`DiagnosticSearchIncomplete`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L247).
- **MySQL: Pure In-Memory Simulation Without I/O**
  - Powered by an internal Go-based physical optimizer simulator ([`backend.Optimize`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/global_search.go#L77)), executing entirely within memory.
  - Individual physical plan evaluations run in tens of microseconds, enabling exploration of thousands of design states in single-digit milliseconds.
  - **Exploration Budgets**:
    - Maximum physical designs attempted: `maxDesigns = 4096`;
    - Maximum new indexes per table: `maxPerTable = 3`.

### Search Algorithms & Design Space Exploration

- **PostgreSQL: Bounded Pairwise Evaluation (`evaluatePairs`)**
  - Source: [`provider.go#L252-L272`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L252-L272)
  - Tests individual candidates first, then evaluates safe pairs ($Pair(A, B)$).
  - Prunes redundant layouts via [`competingLayouts`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L276) (candidates on the same table with matching key columns are treated as mutually exclusive).
  - Halts upon reaching the combination limit without exploring 3-way or higher-order combinations.
- **MySQL: Dynamic Dual-Mode Search (Exhaustive vs. Greedy)**
  - Source: [`global_search.go#L123-L204`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/global_search.go#L123-L204)
  - **Mode A: Exhaustive Depth-First Search ($\le 8$ Candidates)**:
    - Recursively traverses all compatible candidate subsets across all query tables.
    - Evaluates exact global cost across the entire plan tree to guarantee the mathematically optimal set.
  - **Mode B: Two-Stage Greedy Search ($> 8$ Candidates)**:
    - Automatically activates when exhaustive search would cause a combinatorial explosion.
    - **Stage 1 (Pair Seeds)**: Evaluates all candidate pairs to identify hidden complementary baselines.
    - **Stage 2 (Marginal-Gain Greedy)**: Progressively incorporates the candidate offering the steepest incremental cost drop until cost stagnates or budgets expire.

### Synergy Detection Across Multi-Table JOINs

In complex JOIN queries, it is common that creating an index on Table A alone yields zero benefit, and creating an index on Table B alone yields zero benefit, but creating both indexes simultaneously unlocks an Index Nested-Loop or Hash Join that cuts query cost by orders of magnitude ($1 + 1 \gg 0$).

- **PostgreSQL**:
  - Dependent on `evaluatePairs`. If the candidate ordering includes indexes from both sides of the JOIN within the top 2 pairs, PostgreSQL's native planner captures the synergy. Otherwise, combinations beyond the budget remain unexplored.
- **MySQL**:
  - Employs an explicit **Pair Seeds heuristic** ([`global_search.go#L162-L174`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/global_search.go#L162-L174)):
    ```go
    // Pair seeds find bounded complementary designs even when neither index
    // improves the baseline alone. Higher-order synergy remains heuristic.
    ```
  - Even if candidates $A$ and $B$ individually fail to reduce baseline cost, the pair is forcibly evaluated. Once synergy is detected, the pair becomes the foundational seed from which subsequent greedy additions expand.

### Design Memoization, Pruning, and Verification

- **Fingerprinted Memoization**:
  - MySQL maintains [`memo := map[string]attempt`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/global_search.go#L56). Each design state and plan constraint generates a unique structural fingerprint (`globalScenarioFingerprint`).
  - Redundant states encountered during DFS or greedy traversals instantly hit the cache (`DesignCacheHits`), capturing optimization traces without redundant recalculation.
- **Pruning Re-evaluation (Zero Unverified Attribution)**:
  - Source: [`global_search.go#L205-L219`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/global_search.go#L205-L219)
  - If the optimal combination selected is `[Index1, Index2, Index3]`, but the resulting optimal plan only utilizes `Index1` and `Index2` (`Index3` was included but unused):
    - The engine strips the unused `Index3`;
    - **It never blindly attributes the 3-index score to the pruned subset**; it re-evaluates `[Index1, Index2]` through the cost model to mathematically verify that the pruned set maintains valid cost reduction.

---

## 5. What-If Cost Simulation & Verification

| Characteristic | PostgreSQL (Native HypoPG) | MySQL (Internal Cost Model) |
| :--- | :--- | :--- |
| **Source Implementation** | [`pkg/postgresql/cost/native_hypopg/`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go) | [`pkg/mysql/cost/`](file:///Users/ken/git/sql-gunyu/pkg/mysql/cost/) |
| **Engine Source** | PostgreSQL official C extension `hypopg` | Pure Go custom physical query planner simulation |
| **Fidelity** | **100% Native Fidelity**; output reflects the exact PostgreSQL planner executable | **High-Precision Simulation**; models MySQL 8.0 cost constants, disk I/O, and operator paths |
| **Execution Safety** | Dedicated session, repeatable-read snapshot, mandatory `defer` rollback and reset | Pure in-memory computation, zero database execution, absolute physical safety |
| **Supported Operators** | Full native PG operator coverage (SeqScan, IndexScan, BitmapScan, HashJoin, MergeJoin) | Covers Range Scan, Index Ref, Filesort, Temporary Tables, Hash Join, Index Merge |
| **Prerequisites** | Requires `hypopg` extension installed on the target PostgreSQL database | Zero database extension dependencies; runs online or completely offline |

### PostgreSQL: Native HypoPG Sandboxing

- Before evaluation, [`ValidatePlanningIdentity`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L136) verifies that session parameters (`search_path`, GUC variables, role OIDs) match the Agent's baseline.
- Initiates a `REPEATABLE READ` transaction and calls `hypopg_create_index()` to inject hypothetical catalog metadata.
- Issues `EXPLAIN (FORMAT JSON, COSTS ON, VERBOSE ON)` to read native planner cost variations.
- Guaranteed cleanup: `defer` blocks sequentially execute `Rollback`, `Reset`, and `Release` to prevent leaking hypothetical indexes.

### MySQL: Internal Cost Model In-Memory Simulation

- Developed to compensate for MySQL's lack of an official in-engine hypothetical indexing API.
- Reconstructs physical query planning:
  - Table scan costs (data page I/O + row evaluation CPU costs);
  - Index scan and lookup costs (index page traversal + clustered index bookmark lookups + residual predicate CPU filters);
  - JOIN permutation costs (heuristic join ordering and join selectivity);
  - Sort penalty modeling (computes memory buffer vs. disk temporary file filesort costs when indexes fail to satisfy `ORDER BY`).

---

## 6. Statistics Collection & Physical Boundary Defenses

### Statistics Ingestion Comparison

- **PostgreSQL Ingestion**:
  - `pg_class`: Live tuples (`Tuples`), disk blocks (`Pages`), visibility map state (`AllVisiblePages`).
  - `pg_stats`: Distinct values (`n_distinct`), average column width (`avg_width`), most common values/frequencies (`most_common_vals`/`most_common_freqs`), histogram quantiles (`histogram_bounds`), physical correlation (`correlation`).
  - `pg_statistic_ext`: Extended statistics covering cross-column dependencies and multi-column distinct counts.
  - `pg_stat_user_tables`: Last analyze timestamp (`last_autoanalyze`) and unanalyzed row modifications (`n_mod_since_analyze`).
  - Emits health diagnostics via [`statisticsDiagnostics`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/statistics.go#L41) for missing, stale, or target-disabled statistics.
- **MySQL Ingestion**:
  - `information_schema.tables`: `TABLE_ROWS` (small-table threshold evaluation), `DATA_LENGTH`, `INDEX_LENGTH`.
  - `information_schema.statistics`: Column cardinality (`Cardinality`) for selectivity computation.
  - `information_schema.column_statistics`: MySQL 8.0+ JSON column histograms.
  - Controlled page sampling: Permitted lightweight sampling of table data pages to approximate cardinality distributions.

### Physical Validity and Safety Boundaries

- **PostgreSQL Validation ([`validateCandidatePhysicalColumns`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/optimizer/index.go#L221))**:
  - **8 KiB Page Overflow Guard**: Aggregates the estimated byte width of all key and `INCLUDE` columns using `avg_width`. If the estimated tuple width exceeds PostgreSQL's conservative index tuple limit (~2712 bytes), the candidate is flagged as `unsafe`.
  - **Operator Class Compatibility**: Rejects types lacking default B-Tree operator classes (e.g. plain `json` columns must use GIN or expression indexes).
  - **Column Quantity Guard**: Rejects designs exceeding PostgreSQL's limit of 32 columns.
- **MySQL Validation**:
  - **Small-Table Suppression**: Tables under the configurable threshold (default 1000 rows) suppress new index generation and emit informational warnings only.
  - **Prefix & Key Constraints**: Enforces MySQL's 16-column maximum per index and respects InnoDB's prefix byte limit (767 bytes without `innodb_large_prefix`, 3072 bytes with large prefix enabled).
  - **Index Hint Awareness**: Parses existing `USE INDEX`, `FORCE INDEX`, and `IGNORE INDEX` directives, advising hint retirement or substitution where appropriate.

---

## 7. Summary & Architectural Takeaways

The differing architectures of the two recommendation systems directly mirror their database environments:

1. **PostgreSQL Recommendation Prioritizes "Fidelity and Precision"**:
   - Anchored on **Native HypoPG**, all cost reduction claims are directly confirmed by the production PostgreSQL planner, eliminating simulation drift.
   - Tailored to PostgreSQL capabilities, it leverages `INCLUDE` covering columns, NDV-driven key ordering, and strict opclass verification.
2. **MySQL Recommendation Prioritizes "Search Breadth and Depth"**:
   - Anchored on an **Internal Cost Model** and **Global Search**, it explores up to 4096 physical design scenarios in memory without imposing network I/O or lock contention on the database.
   - It tackles MySQL's primary operational pain points (filesort elimination via `ESR`, bookmark lookup reduction via `ERS`, and multi-table JOIN synergy via `Pair Seeds`).
