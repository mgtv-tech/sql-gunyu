# MySQL Cost Modeling and Data Sampling in sql-gunyu


This technical whitepaper details how `sql-gunyu` estimates physical query execution costs and samples table distributions to recommend composite and covering indexes without executing DDL on live databases.

---

## 1. Dual-Core Architecture

`sql-gunyu` acts as an external advisor combining native database facts with an internal analytical cost model:
- **Phase 1: Native Plan Acquisition**: Executes read-only `EXPLAIN FORMAT=JSON` without `ANALYZE` to capture baseline access paths and table statistics.
- **Phase 2: Bounded Statistical Sampling**: Collects raw sample rows via indexed probes into an immutable memory cache (`PageSamples`).
- **Phase 3: Whole-Query Cost Modeling & What-If**: Simulates candidate index performance and compares relative plan costs against the baseline.

---

## 2. Statistical Sampling Architecture

### 2.1 Constraints and Safeguards
- **Zero Lock Contention**: Sampling never runs table scans or acquires table locks.
- **Strict Row Budget**: Default sample size is capped at 40,000 rows per table.
- **Zero Persistence**: Sampled data remains strictly in-memory and is discarded with the agent lifecycle.

### 2.2 Probe Selection
1. **Primary Key / B+ Tree Probes**: Prefers integer/numeric primary keys for uniform random key probes (`WHERE id >= ? LIMIT ?`).
2. **Systematic Fixed-Interval Sampling**: Reads pages at regular intervals to capture data distribution without full table traversals.
3. **Offset Fallback**: Used only when primary keys lack numeric uniformity.

### 2.3 Histogram Construction (MySQL 8.0 Simulation)
The engine constructs in-memory histograms from samples:
- **Singleton Histograms**: Used when distinct value count $NDV \le 254$.
- **Equi-Height Histograms**: Used for continuous distributions ($NDV > 254$), with linear interpolation within buckets.
- **Truncation**: Follows the MySQL 42-character collation prefix rule for string comparison.

---

## 3. Physical Cost Calculation Model

The cost model quantifies execution effort using CPU and I/O cost constants:

$$Cost_{total} = Cost_{I/O} + Cost_{CPU}$$

### 3.1 Memory Buffer Pool Interpolation
The model estimates whether pages reside in InnoDB Buffer Pool or on physical disk based on table size vs. system memory:

$$P_{disk} = \max\left(0, 1.0 - \frac{Size_{BufferPool}}{Size_{Table}}\right)$$
$$Cost_{Page} = P_{disk} \times Cost_{DiskRead} + (1 - P_{disk}) \times Cost_{MemRead}$$

### 3.2 Single-Table Access Method Formulas
- **Const / eq_ref**:
  $$Cost = 1.0 \times Cost_{Page} + 1.0 \times Cost_{CPU}$$
- **Full Table Scan (ALL)**:
  $$Cost = Pages \times Cost_{Page} + Rows_{total} \times Cost_{CPU}$$
- **Covering Index Scan**:
  $$Cost = Pages_{index} \times Cost_{Page} + Rows_{scanned} \times Cost_{CPU}$$
- **Secondary Index Lookup (Non-Covering)**:
  $$Cost = Cost_{IndexRange} + Rows_{matched} \times Cost_{PKLookup} + Rows_{matched} \times Cost_{Eval}$$

---

## 4. Multi-Tier Selectivity & Cardinality Ladder

1. **Tier 1: Sample-Based Simulated Index Dive**: Evaluates predicate matching directly against in-memory sampled rows.
2. **Tier 2: Index Catalog Statistics**: Uses `records_per_key` from `INFORMATION_SCHEMA.STATISTICS`.
3. **Tier 3: Column Histograms**: Evaluates singleton frequencies or equi-height bucket linear interpolations.
4. **Tier 4: Distinct Value Cardinality (NDV)**: Estimates selectivity as $1 / NDV$ for equality.
5. **Tier 5: Heuristic Fallbacks**: Conservative defaults ($10\%$ for range, $0.5\%$ for unindexed equality).

---

## 5. Whole-Query Costing & Join Algorithms

- **Nested Loop Join (NLJ)**: Drives inner table lookups with outer filtered row count.
- **Hash Join**: Evaluates hash table build cost on inner relation and probe cost for outer stream.
- **Sorting & Filesort**: Computes memory quicksort cost ($N \log N$) or multi-way merge I/O cost when result rows exceed `sort_buffer_size`.
- **Materialization**: Accounts for temporary table insertion, indexing, and subsequent read costs.

---

## 6. What-If Comparison Boundaries

- Relative model cost reduction percentages compare candidates within the internal model; they do not guarantee an identical reduction in wall-clock execution time.
- All hypothetical candidates are evaluated within isolated, immutable snapshots.
