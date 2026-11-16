# PostgreSQL Rules Reference Manual

This document is the reference manual for `sql-gunyu` rules targeting **PostgreSQL 16 and 17**.

The PostgreSQL adapter features an independent parser (powered by `libpg_query`), semantic Binder, NativePlan model, and HypoPG hypothetical index provider. The engine provides **193 core detection and recommendation capabilities** (141 standard registry rules, 24 specialized production DDL rules, and 28 plan and candidate index rules).

Rule selection retains diagnosis and advice as separate decisions. Disabling a
parent rule removes its issues; disabling a suggestion ID removes that advice
while retaining the supported diagnosis. Explicit subrule selection does not
include unselected sibling suggestions. Selection and localization do not mutate
the input issues or another request's configuration.

Connected analysis also applies request selection to the existing
`PG.INDEX_RECOMMENDATION` Agent stage. An explicit empty rule list produces no
index candidates or what-if evaluations; selecting only an AST rule retains
that diagnosis without adding unselected index advice. Select
`PG.INDEX_RECOMMENDATION` explicitly to include this stage in a non-default rule
list. Disabling it takes precedence over explicit selection. Metadata and native
EXPLAIN evidence remain available. Static and caller-provided runtime-plan
analysis do not execute the connected index-design stage.

Catalog-backed missing-index diagnostics, ordinary B-tree candidate generation
and expression/partial/trigram index DDL
exclude `pg_catalog`, `information_schema`, TOAST relations, views and foreign
tables. Ordinary tables, partitioned tables and materialized views remain
eligible when their collected facts meet the rule. This does not suppress native
scan observations. Identifiers used for binding and index DDL must be valid UTF-8,
contain no NUL and fit PostgreSQL's 63-byte identifier limit; the renderer rejects
an invalid physical identifier instead of silently truncating it.

---

## Table of Contents

- [I. Basic Syntax & Style Guidelines](#i-basic-syntax--style-guidelines)
- [II. Predicates & NULL Three-Valued Logic](#ii-predicates--null-three-valued-logic)
- [III. Joins & Multi-Table Relations](#iii-joins--multi-table-relations)
- [IV. Grouping, Sorting & DISTINCT](#iv-grouping-sorting--distinct)
- [V. Subqueries, CTEs & Set Operations](#v-subqueries-ctes--set-operations)
- [VI. DML Production Governance & High-Risk Interception](#vi-dml-production-governance--high-risk-interception)
- [VII. Execution Plans & Performance Bottlenecks (EXPLAIN)](#vii-execution-plans--performance-bottlenecks-explain)
- [VIII. PostgreSQL Specialized Index Recommendations & Advanced Features](#viii-postgresql-specialized-index-recommendations--advanced-features)
- [IX. Production DDL Critical Operations Interception (AnalyzeDDL)](#ix-production-ddl-critical-operations-interception-analyzeddl)

---

## I. Basic Syntax & Style Guidelines

This group uses pure AST static analysis without database connections to detect patterns that degrade maintainability or performance.

### 1. `PG.SELECT_STAR`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: `*` or `rel.*` is used in the `SELECT` projection list.
- **Bad Example**:
  ```sql
  SELECT * FROM customers WHERE id = 100;
  ```
- **Good Rewrite**:
  ```sql
  SELECT id, full_name, email FROM customers WHERE id = 100;
  ```
- **Guidance & Troubleshooting**: Avoids network and serialization overhead on wide tables with large columns, prevents future schema changes from breaking consumers, and enables PostgreSQL to leverage Index Only Scans.

### 2. `PG.LIMIT_WITHOUT_ORDER`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: `LIMIT`, `OFFSET`, or `FETCH FIRST` is used without an explicit `ORDER BY`.
- **Guidance & Troubleshooting**: Without ordering, PostgreSQL returns rows according to physical page layout or concurrent write order. Pagination must declare explicit order columns.

### 3. `PG.OFFSET_PAGINATION` & `PG.LARGE_OFFSET`
- **Default Severity**:
  - `PG.OFFSET_PAGINATION`: `NOTICE` (AST, offset between 1 and 50,000)
  - `PG.LARGE_OFFSET`: `WARNING` (> 50,000) / `ERROR` (> 500,000)
- **Bad Example**:
  ```sql
  SELECT id, title FROM posts ORDER BY id LIMIT 20 OFFSET 100000;
  ```
- **Good Rewrite**:
  ```sql
  -- Seek Pagination (Keyset pagination)
  SELECT id, title FROM posts WHERE id > 100000 ORDER BY id LIMIT 20;
  ```
- **Guidance & Troubleshooting**: `OFFSET` reads and discards preceding rows sequentially, consuming buffer pool memory and disk I/O.

### 4. `PG.SQL_TOO_LONG`
- **Default Severity**: `NOTICE` (AST)
- **Trigger**: SQL string length exceeds threshold (default: `SQLMaximumBytes = 2048`).

### 5. `PG.FORBIDDEN_FUNCTION`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Calls sensitive functions specified in `RulePolicy.ForbiddenFunctions` (such as `pg_sleep`).

### 6. `PG.STRING_LITERAL_PADDING`
- **Default Severity**: `NOTICE` (AST)
- **Trigger**: String literals with leading or trailing whitespace (e.g. `' admin '`), indicating potential parameter passing errors.

### 7. `PG.DUPLICATE_RELATION_ALIAS`
- **Default Severity**: **`CRITICAL`** (AST)
- **Trigger**: Duplicate table aliases declared within the same query block (e.g. `FROM users u JOIN orders u ON ...`).
- **Guidance & Troubleshooting**: Severe syntactic ambiguity that invalidates subsequent qualified column references; alias naming must be corrected.

---

## II. Predicates & NULL Three-Valued Logic

This group detects pitfalls in `WHERE`, `HAVING`, and `JOIN ON` conditions.

### 1. `PG.NULL_COMPARISON`
- **Default Severity**: **`CRITICAL`** (AST)
- **Trigger**: Comparison with `NULL` using `=`, `!=`, or `<>`.
- **Boundary**: `IS DISTINCT FROM` and `IS NOT DISTINCT FROM` are explicit
  NULL-safe operators and do not trigger this ordinary-comparison rule.
- **Bad Example**:
  ```sql
  SELECT * FROM tasks WHERE finished_at = NULL;
  ```
- **Good Rewrite**:
  ```sql
  SELECT * FROM tasks WHERE finished_at IS NULL;
  ```
- **Guidance & Troubleshooting**: Core SQL three-valued logic pitfall. In PostgreSQL, `expr = NULL` evaluates to `UNKNOWN`, causing the query to always return an empty result set.

### 2. `PG.NOT_IN_LIST_CONTAINS_NULL`
- **Default Severity**: **`CRITICAL`** (AST)
- **Trigger**: Explicit `NULL` literal in a `NOT IN (...)` list.
- **Bad Example**:
  ```sql
  SELECT id FROM users WHERE status NOT IN ('ACTIVE', 'PENDING', NULL);
  ```
- **Guidance & Troubleshooting**: If a `NULL` is present in the list, comparing any value against it results in `UNKNOWN`, causing the entire `NOT IN` condition to evaluate false and returning zero rows.

### 3. `PG.NOT_IN_SUBQUERY_NULL_SEMANTICS`
- **Default Severity**: `WARNING` (AST / Catalog)
- **Trigger**: `NOT IN (SELECT col FROM ...)` where `col` may contain NULL.
- **Guidance & Troubleshooting**:
  - If any row returned by the subquery has `col IS NULL`, the outer query returns an empty result set.
  - **Smart Suppression**: Automatically suppressed if the catalog indicates the column has an `attnotnull` constraint.
  - **Good Rewrite**: Rewrite to `NOT EXISTS (SELECT 1 FROM ... WHERE outer.id = inner.id)`.

### 4. `PG.LEADING_WILDCARD_LIKE`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: `LIKE` or `ILIKE` pattern begins with `%` or `_`.
- **Guidance & Troubleshooting**: B-tree indexes cannot be used for leading wildcards. For leading wildcard searches, see `PG.TRGM_LIKE_CANDIDATE` for GIN/GiST index creation using `pg_trgm`.

### 5. `PG.LIKE_WITHOUT_WILDCARD`
- **Default Severity**: `NOTICE` (AST)
- **Trigger**: `LIKE` pattern contains no wildcards. Suggests using `=` directly.

### 6. `PG.CONSTANT_PREDICATE`
- **Default Severity**: `WARNING` / **`CRITICAL`** (Critical in root DML blocks)
- **Trigger**: Explicit tautology or contradiction (e.g. `WHERE 1 = 1` or `WHERE 1 = 0`).
- **Guidance & Troubleshooting**: Tautologies in UPDATE/DELETE often indicate missing conditions in dynamic SQL construction.

### 7. `PG.SAME_COLUMN_COMPARISON`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Column compared to itself (e.g. `WHERE col = col`). Typically a typo or logic bug.

### 8. `PG.PREDICATE_EXPRESSION`
- **Default Severity**: `WARNING` (AST / Catalog)
- **Trigger**: Functions or arithmetic operations applied to filtered columns (e.g. `WHERE lower(email) = '...'`).
- **Guidance & Troubleshooting**: A column expression may prevent direct use of an ordinary B-tree key; expression indexes and planner transformations require separate evidence. Both wrapped operands retain separate findings. Exact catalog keys and SQL/native bindings for all operands can combine a WHERE or ON expression with its own sequential-scan diagnostic, inheriting its severity and retaining alias, plan path, estimated output rows and predicate sources. Partial OR explanations, preserved JOIN sides, served same-key predicates, ambiguous or shadowed aliases and uncertain index alternatives keep independent scan diagnostics. No executable rewrite or index DDL is emitted by this rule.

### 9. `PG.PREDICATE_TYPE_MISMATCH`
- **Default Severity**: `WARNING` (AST + Catalog)
- **Trigger**: A direct WHERE column and a known typed value or another direct column have different built-in type families. Unknown strings, domains and extension types do not prove a mismatch. PostgreSQL may reject the comparison during planning; this diagnostic does not assert that implicit coercion occurred.

---

## III. Joins & Multi-Table Relations

### 1. `PG.CROSS_JOIN` & `PG.IMPLICIT_CROSS_JOIN`
- **Default Severity**: **`ERROR`** (AST)
- **Trigger**: Explicit `CROSS JOIN` or comma-separated `FROM a, b` without join predicates.
- **Guidance & Troubleshooting**: Cartesian product causes exponential row multiplication; accidental execution must be prevented.

### 2. `PG.TOO_MANY_RELATIONS`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Number of relations in a single query block exceeds threshold (default: `MaximumRelations = 3`).
- **Guidance & Troubleshooting**: Exceeding `join_collapse_limit` causes exponential planning time; recommend decomposing or denormalizing.

### 3. `PG.UNQUALIFIED_JOIN_COLUMN`
- **Default Severity**: `NOTICE` (AST)
- **Trigger**: Join columns in `JOIN ... ON` lack relation name or alias prefixes.

### 4. `PG.JOIN_COLUMN_WITHOUT_INDEX`
- **Default Severity**: `WARNING` (AST + Catalog + EXPLAIN)
- **Trigger**: In Nested Loop joins, inner side has high row count but completely lacks an index on join keys.
- **Guidance & Troubleshooting**: Forces full table scans on the inner relation for each outer row. An index on the join key is critical.

### 5. `PG.JOIN_COLUMN_TYPE_MISMATCH`
- **Default Severity**: `WARNING` (AST + Catalog)
- **Trigger**: Data type families on join key sides are incompatible. Qualified ON predicates require matching native join evidence; INNER JOIN USING can use parser-proven left/right column identities. Direct projections through derived tables or CTEs retain physical query-block ownership.

### 6. `PG.COLLATION_MISMATCH`
- **Default Severity**: `WARNING` (AST + Catalog)
- **Trigger**: Join key collation OIDs differ, inhibiting Merge Joins and index lookups.

---

## IV. Grouping, Sorting & DISTINCT

### 1. `PG.GROUP_BY_TOO_MANY` / `PG.ORDER_BY_TOO_MANY`
- **Default Severity**: `NOTICE` (≥3 items) / `WARNING` (≥5 items)
- **Trigger**: Excessive grouping or sorting columns, increasing memory and sort overhead.

### 2. `PG.GROUP_BY_EXPRESSION` / `PG.ORDER_BY_EXPRESSION`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Complex functions or expressions inside GROUP BY or ORDER BY clauses.

### 3. `PG.ORDER_BY_RANDOM`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Using `ORDER BY random()` for random sampling.
- **Guidance & Troubleshooting**: Computes random numbers for every row and performs a full sort. Use `TABLESAMPLE` or application-level sampling instead.

### 4. `PG.MIXED_ORDER_DIRECTIONS`
- **Default Severity**: `NOTICE` (AST)
- **Trigger**: Mixed ASC and DESC directions in `ORDER BY` (e.g. `ORDER BY c1 ASC, c2 DESC`).
- **Guidance & Troubleshooting**: PostgreSQL B-tree indexes support directional ordering. For high-frequency queries, consider creating: `CREATE INDEX ... (c1 ASC, c2 DESC)`.

### 5. `PG.DISTINCT_ON_WITHOUT_ORDER`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Using PostgreSQL-specific `DISTINCT ON (col)` without an `ORDER BY`.
- **Guidance & Troubleshooting**: `DISTINCT ON` depends on `ORDER BY` to determine which row is retained per group; without ordering, retained rows are unpredictable.

### 6. `PG.DISTINCT_ON_ORDER_MISMATCH`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: The leftmost prefix of `ORDER BY` does not match the columns specified in `DISTINCT ON`.

---

## V. Subqueries, CTEs & Set Operations

### 1. `PG.SUBQUERY_COUNT_EXCEEDS` / `PG.SUBQUERY_DEPTH_EXCEEDS`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Total subqueries exceed 10, or nesting depth exceeds 3 levels.

### 2. `PG.SCALAR_SUBQUERY_PREDICATE`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Scalar subquery nested in filter predicates, risking row-by-row probe overhead.

### 3. `PG.CTE_MATERIALIZED_SINGLE_REF`
- **Default Severity**: `NOTICE` (AST)
- **Trigger**: Explicit `WITH cte AS MATERIALIZED (...)` where the CTE is referenced only once.
- **Guidance & Troubleshooting**: Materialization prevents predicate pushdown into the CTE. Remove `MATERIALIZED` to allow query inlining.

### 4. `PG.RECURSIVE_CTE_WITHOUT_GUARD`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Recursive CTE lacks a termination guard or `CYCLE` loop check, risking infinite loops.

### 5. `PG.SET_OPERATION_DEDUPLICATION`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: `UNION`, `INTERSECT`, or `EXCEPT` used without `ALL`.
- **Guidance & Troubleshooting**: Without `ALL`, an expensive deduplication sort is enforced. Use `UNION ALL` if duplicates are acceptable or absent.

---

## VI. DML Production Governance & High-Risk Interception

### 1. `PG.DML_WITHOUT_WHERE`
- **Default Severity**: **`CRITICAL`** (AST)
- **Trigger**: `UPDATE` or `DELETE` statement lacking a `WHERE` clause.

### 2. `PG.INSERT_WITHOUT_COLUMNS`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: `INSERT` statement without an explicit column list.

### 3. `PG.INSERT_VALUE_COUNT_MISMATCH`
- **Default Severity**: **`CRITICAL`** (AST)
- **Trigger**: Number of supplied `VALUES` parameters does not match target column count.

### 4. `PG.INSERT_TOO_MANY_ROWS`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Rows in a single `INSERT VALUES` batch exceed threshold (default: `InsertMaximumRows = 1000`). Large batches increase WAL pressure and lock contention.

### 5. `PG.MULTI_RELATION_DML`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Usage of `UPDATE ... FROM` or `DELETE ... USING`. Duplicates in source tables may lead to nondeterministic multi-updates.

### 6. `PG.ON_CONFLICT_UPDATE`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Usage of `ON CONFLICT DO UPDATE` (Upsert). Flags write amplification and row lock contention under high concurrency.

### 7. `PG.ROW_LOCKING`
- **Default Severity**: `WARNING` (AST)
- **Trigger**: Explicit row locking: `FOR UPDATE`, `FOR NO KEY UPDATE`, `FOR SHARE`, `FOR KEY SHARE`.

### 8. `PG.IDENTITY_COLUMN_EXPLICIT_VALUE`
- **Default Severity**: `WARNING` (AST + Catalog)
- **Trigger**: Explicit value inserted into an auto-increment column defined as `GENERATED ALWAYS AS IDENTITY`.

---

## VII. Execution Plans & Performance Bottlenecks (EXPLAIN)

This group consumes PostgreSQL native execution plan trees (NativePlan):

### 1. `PG.SEQUENTIAL_SCAN`
- **Default Severity**: Tiered (`INFO` for small tables, `WARNING` for medium tables, `ERROR` for large tables)
- **Trigger**: `Seq Scan` or `Parallel Seq Scan` in the execution plan. Distinct aliases and native plan paths retain separate diagnostics, including self joins. A scan can be combined with a proven expression finding only for that same occurrence.
- **Guidance & Troubleshooting**: Evaluates table cardinality and filter columns, suggesting B-tree index creation or partition pruning.

### 2. `PG.EXPLICIT_SORT`
- **Default Severity**: `ERROR` (EXPLAIN)
- **Trigger**: Explicit `Sort` or `Incremental Sort` node on large datasets (≥10,000 rows).

### 3. `PG.HIGH_NESTED_LOOP`
- **Default Severity**: `WARNING` / `ERROR`
- **Trigger**: Large cardinality Nested Loop (estimated rows > 10,000), suggesting the planner may have chosen an suboptimal join method over Hash or Merge Join.

### 4. `PG.SORT_DISK_SPILL` & `PG.HASH_BATCH_SPILL`
- **Default Severity**: **`ERROR`** (Runtime Plan)
- **Trigger**:
  - `PG.SORT_DISK_SPILL`: Sort exceeds `work_mem` and spills to disk (External Sort).
  - `PG.HASH_BATCH_SPILL`: Hash Join or HashAgg exceeds memory and splits into multiple disk batches.
- **Guidance & Troubleshooting**: Spilling to disk severely degrades performance. Increase `work_mem` for the session or optimize SQL to reduce tuple width.

### 5. `PG.INEFFICIENT_INDEX_FILTER`
- **Default Severity**: `WARNING` (Runtime Plan)
- **Trigger**: Index scan matches index condition (`Index Cond`), but discards a large fraction of tuples during heap table filtering (`Filter`).
- **Guidance & Troubleshooting**: Indicates existing index does not sufficiently cover query filters; adjust index column order or include filtered columns.

### 6. `PG.LOSSY_BITMAP_RECHECK`
- **Default Severity**: `WARNING` (Runtime Plan)
- **Trigger**: Bitmap Heap Scan produces "Lossy blocks", forcing row-by-row rechecks of heap pages because `work_mem` was insufficient for an exact bitmap.

### 7. `PG.PARTITION_PRUNING_INEFFECTIVE`
- **Default Severity**: `WARNING` (Catalog + EXPLAIN)
- **Trigger**: Partitioned table query fails to prune effectively, still scanning over 80% of child partitions.

---

## VIII. PostgreSQL Specialized Index Recommendations & Advanced Features

The optimizer provides advanced candidate index recommendations tailored to PostgreSQL's index ecosystem:

### 1. `PG.JSONB_GIN_CANDIDATE` (JSONB GIN Index Recommendation)
- **Use Case**: Queries using containment/existence operators (`@>`, `?`, `?|`, `?&`) on `jsonb` columns during full table scans.
- **Generated DDL**:
  ```sql
  CREATE INDEX idx_user_metadata_gin ON users USING gin (metadata);
  ```

### 2. `PG.TRGM_LIKE_CANDIDATE` (Trigram Fuzzy Matching Index)
- **Use Case**: Leading wildcard fuzzy matching (`WHERE name LIKE '%tech%'`) when `pg_trgm` extension is installed.
- **Generated DDL**:
  ```sql
  CREATE INDEX idx_name_trgm ON articles USING gin (name gin_trgm_ops);
  -- Or GiST for high-frequency updates and sorting:
  CREATE INDEX idx_name_trgm_gist ON articles USING gist (name gist_trgm_ops);
  ```

### 3. `PG.PARTIAL_INDEX_CANDIDATE` (Partial Index Recommendation)
- **Use Case**: Queries with constant state predicates (e.g. `WHERE is_deleted = false` or `WHERE status IS NULL`) where the status accounts for a small fraction of data (high skew).
- **Generated DDL**:
  ```sql
  CREATE INDEX idx_orders_active ON orders (customer_id, created_at) WHERE is_deleted = false;
  ```
- **Benefit**: Indexes only relevant rows, reducing index size by 70%-90% and improving write throughput.

### 4. `PG.EXPRESSION_INDEX_CANDIDATE` (Expression Index)
- **Use Case**: Filtering or sorting on immutable functions such as `lower(email)` or `date(created_at)`.
- **Generated DDL**:
  ```sql
  CREATE INDEX idx_users_lower_email ON users (lower(email));
  ```

### 5. `PG.WHERE_COLUMN_WITHOUT_INDEX` & `PG.COMPOSITE_INDEX_LEADING_COLUMN`
- Detects missing catalog search keys and missing leading columns in ordinary composite B-tree indexes. These rules emit diagnostic-only findings; they do not create DDL.
- Nested physical references and parser-proven direct projections retain query-block and alias identity. A prefix in another block cannot suppress a finding. Expressions, LIMIT, aggregation, materialization and outer-join null extension block unproven derived-column attribution. Native index paths suppress a finding only when the physical relation and alias are unambiguous across all blocks.

---

## IX. Production DDL Critical Operations Interception (`AnalyzeDDL`)

Modifying PostgreSQL table schemas in production can acquire `ACCESS EXCLUSIVE` locks that block all concurrent reads and writes. The engine provides 21 specialized DDL audit rules:

1. **`PG.DDL_CREATE_INDEX_CONCURRENTLY`**:
   - Production index creation must specify `CONCURRENTLY` to avoid prolonged table locks during index build.
2. **`PG.DDL_ADD_COLUMN_VOLATILE_DEFAULT`**:
   - Adding a column with a volatile default function (e.g. `random()`, custom time functions) forces a full table rewrite and heavy locking.
3. **`PG.DDL_ADD_NOT_NULL_WITHOUT_CONSTRAINT`**:
   - Directly adding `NOT NULL` to an existing large table requires a full table scan under lock. Best practice: add `CHECK (...) NOT VALID` first, then execute `VALIDATE CONSTRAINT` separately during off-peak hours.
4. **`PG.DDL_DROP_TABLE_CASCADE`**:
   - Blocks table drops using `CASCADE` to prevent accidental deletion of dependent foreign key tables or views.
5. **`PG.DDL_ALTER_COLUMN_TYPE`**:
   - Changing column data types that are not binary-compatible causes a full physical table rewrite and long table locks.
