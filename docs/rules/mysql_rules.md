# MySQL Rules Reference Manual

This document is the reference manual for `sql-gunyu` rules targeting the MySQL optimizer.

The engine implements **10 top-level rule families, 66 independently configurable sub-rules**, and a **Candidate Index Recommendation** mechanism driven by a whole-query cost model.

---

## Table of Contents

- [I. SQL Style & Writing Guidelines (sql_style)](#i-sql-style--writing-guidelines-sql_style)
- [II. DML Production Safety (dml)](#ii-dml-production-safety-dml)
- [III. Grouping & Sorting Standards (groupby_orderby)](#iii-grouping--sorting-standards-groupby_orderby)
- [IV. JOIN Static Analysis (join_static)](#iv-join-static-analysis-join_static)
- [V. WHERE Clause Auditing (where_audit)](#v-where-clause-auditing-where_audit)
- [VI. Common Table Expressions (cte)](#vi-common-table-expressions-cte)
- [VII. Table Access & Plan Diagnostics (table_index)](#vii-table-access--plan-diagnostics-table_index)
- [VIII. JOIN Dynamic Execution Analysis (join)](#viii-join-dynamic-execution-analysis-join)
- [IX. Sorting & Temporary Tables Dynamic Analysis (sort_group)](#ix-sorting--temporary-tables-dynamic-analysis-sort_group)
- [X. Subquery Execution Analysis (subquery)](#x-subquery-execution-analysis-subquery)
- [XI. Candidate Index Recommendation & Opportunities (Candidate Index & Opportunity)](#xi-candidate-index-recommendation--opportunities-candidate-index--opportunity)

---

## I. SQL Style & Writing Guidelines (`sql_style`)

This family relies purely on AST static analysis to enforce day-to-day query writing standards and avoid hazard-prone SQL patterns.

### 1. `sql_style.select_star`
- **IssueType**: `SELECT_STAR`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `NOTICE`
- **Trigger**: Projection list in a `SELECT` query uses `*` or `table.*` wildcards.
- **Bad Example**:
  ```sql
  SELECT * FROM users WHERE id = 1001;
  ```
- **Good Rewrite**:
  ```sql
  SELECT id, username, email, status FROM users WHERE id = 1001;
  ```
- **Guidance & Troubleshooting**:
  1. Explicitly list needed columns to reduce network transfer and client-side deserialization overhead.
  2. Prevent future schema changes (e.g., adding large `TEXT`/`BLOB` columns) from causing throughput degradation.
  3. Avoid inhibiting Covering Index execution paths that eliminate table lookups (bookmarks/back-to-table lookups).

### 2. `sql_style.limit_no_order_by`
- **IssueType**: `LIMIT_NO_ORDER_BY`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `WARNING`
- **Trigger**: Query uses a `LIMIT` clause without an explicit `ORDER BY`.
- **Bad Example**:
  ```sql
  SELECT id, title FROM articles WHERE status = 'PUBLISHED' LIMIT 10;
  ```
- **Good Rewrite**:
  ```sql
  SELECT id, title FROM articles WHERE status = 'PUBLISHED' ORDER BY publish_time DESC LIMIT 10;
  ```
- **Guidance & Troubleshooting**: Relational databases do not guarantee physical return order without sorting. Concurrent updates or data reorganization can cause inconsistent pagination results; pagination requires deterministic order columns.

### 3. `sql_style.sql_length`
- **IssueType**: `SQL_TOO_LONG`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `NOTICE`
- **Trigger**: Total byte length of a single SQL statement exceeds threshold (default: `MaxSQLLength = 2048`).
- **Guidance & Troubleshooting**: Overly long SQL typically indicates huge bulk inserts, giant IN lists, or excessive nested subqueries. This increases parser and packet buffer overhead; split into smaller batches.

### 4. `sql_style.where_in_too_many`
- **IssueType**: `WHERE_IN_TOO_MANY`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `WARNING`
- **Trigger**: Number of constant elements in `WHERE ... IN (...)` exceeds threshold (default: `MaxWhereInItems = 20`).
- **Bad Example**:
  ```sql
  SELECT * FROM orders WHERE id IN (1, 2, 3, ... hundreds of IDs);
  ```
- **Good Rewrite**:
  - Split large IN lists into batches of 50-100 in the application layer.
  - Or join with a temporary table: `JOIN temp_ids t ON orders.id = t.id`.
- **Guidance & Troubleshooting**: Very long IN lists can cause excessive range scan cost estimations or trigger `eq_range_index_dive_limit`, falling back to coarse statistics.

### 5. `sql_style.where_in_no_where`
- **IssueType**: `WHERE_IN_NO_WHERE`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `WARNING`
- **Trigger**: Subquery in `IN (SELECT ...)` contains no `WHERE` filter condition.
- **Bad Example**:
  ```sql
  SELECT id FROM users WHERE department_id IN (SELECT id FROM departments);
  ```
- **Guidance & Troubleshooting**: Subquery scans the entire table; large tables incur heavy materialization or hash deduplication costs. Add filter conditions or rewrite as a JOIN.

### 6. `sql_style.limit_exceed`
- **IssueType**: `LIMIT_EXCEED`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `WARNING`
- **Trigger**: Row count in `LIMIT count` exceeds threshold (default: `MaxLimitCount = 10000`).
- **Guidance & Troubleshooting**: Fetching massive row batches consumes database connection memory and risks network packet blocking. Use smaller batches or cursor-based streaming.

### 7. `sql_style.limit_no_use_offset`
- **IssueType**: `LIMIT_NO_USE_OFFSET`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `NOTICE`
- **Trigger**: Query uses a positive `OFFSET`.
- **Bad Example**:
  ```sql
  SELECT id, name FROM users ORDER BY id LIMIT 20 OFFSET 50000;
  ```
- **Good Rewrite**:
  ```sql
  -- Keyset pagination based on previous cursor
  SELECT id, name FROM users WHERE id > 50000 ORDER BY id LIMIT 20;
  ```
- **Guidance & Troubleshooting**: `OFFSET` reads `offset + limit` rows and discards the first `offset` rows. High offsets lead to severe CPU and disk waste.

### 8. `sql_style.limit_offset_exceed`
- **IssueType**: `LIMIT_OFFSET_EXCEED`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `WARNING` (exceeding `LargeOffsetWarnThreshold = 50000`) / `ERROR` (exceeding `LargeOffsetErrorThreshold = 500000`)
- **Trigger**: `OFFSET` value exceeds the warning or error threshold.
- **Guidance & Troubleshooting**: Deep pagination causes drastic performance degradation. Use deferred joins (fetching primary keys via subquery first then joining back) or keyset pagination.

### 9. `sql_style.forbid_func`
- **IssueType**: `FORBIDDEN_FUNC`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `WARNING`
- **Trigger**: Calls functions blacklisted in `RulePolicy.ForbiddenFunctions` (such as `sleep`, `benchmark`).
- **Guidance & Troubleshooting**: Avoid executing functions that can block threads, exhaust server resources, or bypass security checks.

### 10. `sql_style.value_string_space`
- **IssueType**: `VALUE_STRING_SPACE`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `NOTICE`
- **Trigger**: String literal in comparison predicate contains leading or trailing spaces (e.g. `' admin '`).
- **Guidance & Troubleshooting**: Verify whether application parameters contain unintentional spaces. Trim inputs in the application layer.

---

## II. DML Production Safety (`dml`)

This family audits `UPDATE`, `DELETE`, and `INSERT` statements to intercept destructive accidental modifications and lock contention.

### 1. `dml.insert_require_columns`
- **IssueType**: `INSERT_REQUIRE_COLUMNS`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `WARNING`
- **Trigger**: `INSERT` statement lacks an explicit column list.
- **Bad Example**:
  ```sql
  INSERT INTO users VALUES (1, 'Alice', 'active');
  ```
- **Good Rewrite**:
  ```sql
  INSERT INTO users (id, username, status) VALUES (1, 'Alice', 'active');
  ```
- **Guidance & Troubleshooting**: Adding columns or reordering columns in future schema changes will cause column-less inserts to fail or write corrupted data.

### 2. `dml.insert_autoincrement`
- **IssueType**: `INSERT_AUTOINCREMENT`
- **Dependency**: AST + Metadata (`RequiresAST | RequiresMetadata`)
- **Default Severity**: `WARNING`
- **Trigger**: `INSERT` statement explicitly specifies values for an `AUTO_INCREMENT` primary key column.
- **Guidance & Troubleshooting**: Explicit inserts can inflate the auto-increment counter or cause key collisions; allow the database to auto-generate values instead.

### 3. `dml.lock_update`
- **IssueType**: `LOCK_UPDATE`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: `WARNING`
- **Trigger**: Query explicitly uses `FOR UPDATE` or `LOCK IN SHARE MODE` row locking.
- **Guidance & Troubleshooting**: Flags exclusive lock risks. Long transactions or queries that fail to hit unique indexes degenerate to gap/next-key locks, easily triggering deadlocks and blocking cascades.

### 4. `dml.update_delete_no_where`
- **IssueType**: `UPDATE_DELETE_NO_WHERE`
- **Dependency**: Offline AST (`RequiresAST`)
- **Default Severity**: **`CRITICAL`**
- **Trigger**: `UPDATE` or `DELETE` statement has no `WHERE` clause.
- **Bad Example**:
  ```sql
  DELETE FROM order_items;
  UPDATE accounts SET balance = 0;
  ```
- **Guidance & Troubleshooting**: **Fatal production risk!** Clears or corrupts entire tables. Change approval pipelines must strictly block such statements.

---

## III. Grouping & Sorting Standards (`groupby_orderby`)

This family checks `GROUP BY` and `ORDER BY` clauses for style and potential sort/temporary table overhead.

### 1. `groupby_orderby.groupby_too_many_item`
- **IssueType**: `GROUPBY_TOO_MANY_ITEMS`
- **Default Severity**: `NOTICE` (≥3 columns) / `WARNING` (≥5 columns)
- **Trigger**: Too many aggregate columns in `GROUP BY`.
- **Guidance & Troubleshooting**: Multi-column grouping requires large internal temporary tables for hashing and deduplication.

### 2. `groupby_orderby.groupby_op_on_item`
- **IssueType**: `GROUPBY_OP_ON_ITEM`
- **Default Severity**: `WARNING`
- **Trigger**: Functions or arithmetic operations applied to `GROUP BY` columns (e.g. `GROUP BY DATE(create_time)`).
- **Guidance & Troubleshooting**: Breaks index ordering, forcing temporary tables for row-by-row calculation before grouping. Use generated columns with indexes instead.

### 3. `groupby_orderby.groupby_diff_table`
- **IssueType**: `GROUPBY_DIFF_TABLE`
- **Default Severity**: `WARNING`
- **Trigger**: Group-by columns come from multiple different physical tables in a join query.
- **Guidance & Troubleshooting**: Cross-table grouping necessitates memory or on-disk temporary tables. Push aggregation into single-table subqueries first.

### 4. `groupby_orderby.groupby_const_or_ordinal`
- **IssueType**: `GROUPBY_CONST_OR_ORDINAL`
- **Default Severity**: `NOTICE`
- **Trigger**: Numeric ordinals (e.g. `GROUP BY 1, 2`) or literal constants used in `GROUP BY`.
- **Guidance & Troubleshooting**: Positional ordinals silently change meaning when projection columns shift. Write explicit column names.

### 5. `groupby_orderby.groupby_no_order_by`
- **IssueType**: `GROUPBY_NO_ORDER_BY`
- **Default Severity**: `NOTICE`
- **Trigger**: Query contains `GROUP BY` without an explicit `ORDER BY`.
- **Guidance & Troubleshooting**: Starting with MySQL 8.0, implicit sorting on GROUP BY columns was removed. If output ordering is required, add an explicit `ORDER BY`.

### 6. `groupby_orderby.groupby_nondeterministic`
- **IssueType**: `GROUPBY_NONDETERMINISTIC`
- **Default Severity**: `WARNING`
- **Trigger**: Non-deterministic functions (e.g. `RAND()`, `UUID()`) in group-by expressions.

### 7. `groupby_orderby.orderby_too_many_item`
- **IssueType**: `ORDERBY_TOO_MANY_ITEMS`
- **Default Severity**: `NOTICE` (≥3 columns) / `WARNING` (≥5 columns)
- **Trigger**: Too many sorting columns in `ORDER BY`.
- **Guidance & Troubleshooting**: Too many order-by columns cannot be covered by composite indexes, exhausting `sort_buffer_size` and triggering filesort on disk.

### 8. `groupby_orderby.orderby_op_on_item`
- **IssueType**: `ORDERBY_OP_ON_ITEM`
- **Default Severity**: `WARNING`
- **Trigger**: Expressions or functions on sort columns (e.g. `ORDER BY ABS(score)`).
- **Guidance & Troubleshooting**: Cannot utilize B-tree index ordering; forces row-by-row computation and filesort.

### 9. `groupby_orderby.orderby_const_item`
- **IssueType**: `ORDERBY_CONST_ITEM`
- **Default Severity**: `NOTICE`
- **Trigger**: Meaningless literal constants mixed into `ORDER BY` (e.g. `ORDER BY 'name', id`).

### 10. `groupby_orderby.orderby_not_column`
- **IssueType**: `ORDERBY_NOT_COLUMN`
- **Default Severity**: `WARNING`
- **Trigger**: Sort expression references invalid nodes or irregular symbols.

### 11. `groupby_orderby.orderby_mixed_asc_desc`
- **IssueType**: `ORDERBY_MIXED_ASC_DESC`
- **Default Severity**: `NOTICE`
- **Trigger**: Mixed ASC and DESC directions in multi-column `ORDER BY` (e.g. `ORDER BY a ASC, b DESC`).
- **Guidance & Troubleshooting**: In MySQL 5.7 and older, indexes only scan in one direction, so mixed directions force filesort. In MySQL 8.0+, verify whether a descending index exists.

### 12. `groupby_orderby.orderby_column_length`
- **IssueType**: `ORDERBY_COLUMN_LENGTH`
- **Dependency**: AST + Meta + EXPLAIN
- **Default Severity**: `WARNING`
- **Trigger**: Total byte width of sorting columns exceeds threshold (default: `OrderByMaxColumnLength = 255` bytes).
- **Guidance & Troubleshooting**: Overly wide columns cause MySQL sorting algorithms to degrade from single-pass (modified sort) to two-pass (reading row IDs and sorting keys, then fetching whole rows again), doubling disk I/O.

---

## IV. JOIN Static Analysis (`join_static`)

This family evaluates multi-table join syntax trees and table metadata offline.

### 1. `join_static.max_table`
- **IssueType**: `JOIN_MAX_TABLE`
- **Default Severity**: `WARNING`
- **Trigger**: Number of joined physical tables in a single query block exceeds threshold (default: `MaxJoinTables = 3`).
- **Guidance & Troubleshooting**: Excessive joins expand join permutation search space and risk poor execution plans. Consider denormalization or application-layer aggregation.

### 2. `join_static.no_condition`
- **IssueType**: `JOIN_NO_CONDITION`
- **Default Severity**: **`ERROR`**
- **Trigger**: Joined tables lack `ON` conditions or use comma syntax without join filters.
- **Bad Example**:
  ```sql
  SELECT * FROM users, orders;
  SELECT * FROM users JOIN orders ON 1 = 1;
  ```
- **Guidance & Troubleshooting**: Produces a Cartesian Product with `M * N` row multiplication, threatening database stability.

### 3. `join_static.cross_schema`
- **IssueType**: `JOIN_CROSS_SCHEMA`
- **Default Severity**: `WARNING`
- **Trigger**: Joins across different schemas/databases (e.g. `FROM db_a.tbl JOIN db_b.tbl`).
- **Guidance & Troubleshooting**: Violates database isolation boundaries; creates consistency risks in microservice splits and cross-region replication.

### 4. `join_static.where_col_no_alias`
- **IssueType**: `JOIN_WHERE_COL_NO_ALIAS`
- **Default Severity**: `NOTICE`
- **Trigger**: Filter columns in `WHERE` lack table alias prefixes in a multi-table query.
- **Bad Example**:
  ```sql
  SELECT * FROM users u JOIN profiles p ON u.id = p.user_id WHERE status = 1;
  ```
- **Good Rewrite**:
  ```sql
  SELECT * FROM users u JOIN profiles p ON u.id = p.user_id WHERE u.status = 1;
  ```
- **Guidance & Troubleshooting**: Eliminates ambiguity. If both tables later acquire columns with the same name, queries fail with `Column 'status' in where clause is ambiguous`.

### 5. `join_static.field_no_alias`
- **IssueType**: `JOIN_FIELD_NO_ALIAS`
- **Default Severity**: `NOTICE`
- **Trigger**: Selected projection columns lack table alias prefixes in a multi-table query.

### 6. `join_static.field_wildcard`
- **IssueType**: `JOIN_FIELD_WILDCARD`
- **Default Severity**: `WARNING`
- **Trigger**: Multi-table query uses `SELECT *`.
- **Guidance & Troubleshooting**: Overwrites identically named columns from different tables and multiplies bookmark lookup costs.

### 7. `join_static.on_op_col`
- **IssueType**: `JOIN_ON_OP_COL`
- **Default Severity**: `WARNING`
- **Trigger**: Functions or arithmetic operations applied to join keys in `JOIN ... ON`.
- **Bad Example**:
  ```sql
  SELECT * FROM a JOIN b ON a.id = CAST(b.uid AS SIGNED);
  ```
- **Guidance & Troubleshooting**: Prevents index lookups on the driven table, degrading to full table scans.

### 8. `join_static.on_not_index`
- **IssueType**: `JOIN_ON_NOT_INDEX_AST`
- **Dependency**: AST + Meta
- **Default Severity**: `WARNING`
- **Trigger**: Join key on the driven table has no usable index prefix in metadata.
- **Guidance & Troubleshooting**: Add an index on the driven table's join column to enable fast `ref` / `eq_ref` lookups.

### 9. `join_static.on_col_type`
- **IssueType**: `JOIN_ON_COL_TYPE_MISMATCH`
- **Dependency**: AST + Meta
- **Default Severity**: `WARNING`
- **Trigger**: Join key data types are incompatible (e.g. `INT` joined with `VARCHAR`).
- **Guidance & Troubleshooting**: Implicit type conversions invalidate indexes on the driven table. Align column definitions across schemas.

### 10. `join_static.on_col_charset`
- **IssueType**: `JOIN_ON_COL_CHARSET_MISMATCH`
- **Dependency**: AST + Meta
- **Default Severity**: `WARNING`
- **Trigger**: Join key string columns differ in character set or collation (e.g. `utf8mb4_general_ci` vs `utf8mb4_unicode_ci`).
- **Guidance & Troubleshooting**: **Classic production trap!** Collation mismatches force MySQL to apply implicit conversion functions on every row comparison, completely invalidating indexes. Align collations across tables.

---

## V. WHERE Clause Auditing (`where_audit`)

This family focuses on query predicate flaws and leftmost prefix invalidations.

### 1. `where_audit.no_where`
- **IssueType**: `WHERE_NO_WHERE`
- **Default Severity**: `WARNING`
- **Trigger**: Single-table query completely lacks a `WHERE` clause.
- **Guidance & Troubleshooting**: Scanning large tables without filters incurs full table scans; add partition or primary key filters.

### 2. `where_audit.like_fuzzy_match`
- **IssueType**: `WHERE_LIKE_FUZZY_MATCH`
- **Default Severity**: `WARNING`
- **Trigger**: `LIKE` pattern starts with `%` or `_` (leading wildcard).
- **Bad Example**:
  ```sql
  SELECT id FROM users WHERE phone LIKE '%8888';
  ```
- **Good Rewrite**:
  - For suffix matching, store reversed strings with an index: `WHERE phone_reversed LIKE '8888%'`.
  - For general text search, use full-text search or a dedicated search index (e.g. Elasticsearch).
- **Guidance & Troubleshooting**: B-tree indexes navigate by leftmost prefixes; leading wildcards prevent tree search and degrade to full index/table scans.

### 3. `where_audit.like_no_wildcard`
- **IssueType**: `WHERE_LIKE_NO_WILDCARD`
- **Default Severity**: `NOTICE`
- **Trigger**: `LIKE` pattern contains no `%` or `_` wildcards.
- **Bad Example**:
  ```sql
  SELECT id FROM users WHERE username LIKE 'alice';
  ```
- **Good Rewrite**:
  ```sql
  SELECT id FROM users WHERE username = 'alice';
  ```
- **Guidance & Troubleshooting**: For exact matches, `=` conveys intent clearly and allows better optimizer cardinality estimations.

### 4. `where_audit.compare_null`
- **IssueType**: `WHERE_COMPARE_NULL`
- **Default Severity**: **`CRITICAL`**
- **Trigger**: Comparison with `NULL` using `=`, `!=`, or `<>`.
- **Bad Example**:
  ```sql
  SELECT * FROM orders WHERE finished_at = NULL;
  SELECT * FROM orders WHERE finished_at != NULL;
  ```
- **Good Rewrite**:
  ```sql
  SELECT * FROM orders WHERE finished_at IS NULL;
  SELECT * FROM orders WHERE finished_at IS NOT NULL;
  ```
- **Guidance & Troubleshooting**: **Fatal logic flaw!** Under three-valued logic, `any_val = NULL` and `any_val != NULL` evaluate to `UNKNOWN`. Since `WHERE` only retains rows evaluating to `TRUE`, these queries **always return empty sets**!

### 5. `where_audit.or_diff_table`
- **IssueType**: `WHERE_OR_DIFF_TABLE`
- **Default Severity**: **`ERROR`**
- **Trigger**: `OR` condition references columns from different physical tables.
- **Bad Example**:
  ```sql
  SELECT * FROM a JOIN b ON a.id = b.a_id WHERE a.status = 1 OR b.status = 2;
  ```
- **Good Rewrite**:
  ```sql
  SELECT * FROM a JOIN b ON a.id = b.a_id WHERE a.status = 1
  UNION
  SELECT * FROM a JOIN b ON a.id = b.a_id WHERE b.status = 2;
  ```
- **Guidance & Troubleshooting**: Cross-table `OR` cannot utilize single-table indexes, causing join expansion followed by full rescans. Rewrite using `UNION`.

### 6. `where_audit.op_on_column`
- **IssueType**: `WHERE_OP_ON_COLUMN`
- **Dependency**: AST for detection, metadata and native EXPLAIN for confirming index impact.
- **Default Severity**: `NOTICE`. Connected analysis can raise it to `WARNING` when evidence shows that the predicate blocks an existing index.
- **Trigger**: Arithmetic or function operations on columns in `WHERE` conditions.
- In a self-join, the diagnostic follows the table reference bound to the predicate's column.
- **Bad Example**:
  ```sql
  WHERE age + 1 > 18;
  WHERE DATE(created_at) = '2026-01-01';
  ```
- **Good Rewrite**:
  ```sql
  WHERE age > 17;
  WHERE created_at >= '2026-01-01 00:00:00' AND created_at < '2026-01-02 00:00:00';
  ```
- **Guidance & Troubleshooting**: If an equivalent predicate can leave the column bare, compare native EXPLAIN plans to see whether the rewrite enables index access.

### 7. `where_audit.index_invalid_not`
- **IssueType**: `WHERE_INDEX_INVALID_NOT`
- **Default Severity**: `WARNING`
- **Trigger**: Negative conditions: `NOT IN`, `NOT LIKE`, `!=`, `<>`.
- **Guidance & Troubleshooting**: Negative conditions usually select the majority of table rows (poor selectivity), causing the optimizer to choose full table scans. Use positive enumerations where possible.

### 8. `where_audit.index_invalid_op`
- **IssueType**: `WHERE_INDEX_INVALID_OP`
- **Dependency**: AST + Meta
- **Default Severity**: `WARNING`
- **Trigger**: Column has an index, but is used with an unsupported operator (e.g. `REGEXP`).

### 9. `where_audit.check_has_index`
- **IssueType**: `WHERE_CHECK_HAS_INDEX`
- **Dependency**: AST + Meta
- **Default Severity**: `WARNING`
- **Trigger**: Filter columns lack any index coverage in metadata.
- **Guidance & Troubleshooting**: Flags missing indexes and recommends single-column or composite indexes.

### 10. `where_audit.check_index_val_type`
- **IssueType**: `WHERE_CHECK_INDEX_VAL_TYPE`
- **Dependency**: AST + Meta
- **Default Severity**: `WARNING`
- **Trigger**: String column compared to an unquoted numeric literal (e.g. `phone = 13800000000`).
- **Bad Example**:
  ```sql
  -- Column schema: mobile_no varchar(20)
  SELECT * FROM users WHERE mobile_no = 13800138000;
  ```
- **Good Rewrite**:
  ```sql
  SELECT * FROM users WHERE mobile_no = '13800138000';
  ```
- **Guidance & Troubleshooting**: **High-frequency outage cause!** When comparing strings with numbers, MySQL converts the string column to a double-precision float, equivalent to `CAST(mobile_no AS DOUBLE)`, invalidating any index on `mobile_no`.

### 11. `where_audit.combine_index_leftmost`
- **IssueType**: `WHERE_COMBINE_INDEX_LEFTMOST`
- **Dependency**: AST + Meta
- **Default Severity**: `WARNING`
- **Trigger**: Table has a composite index, but the query skips the leftmost column.
- **Bad Example**:
  ```sql
  -- Composite index: idx_a_b_c (a, b, c)
  SELECT * FROM tbl WHERE b = 1 AND c = 2;
  ```
- **Guidance & Troubleshooting**: Composite indexes are sorted by leftmost prefix; skipping leading column `a` prevents B-tree range pruning and degrades to full index/table scans.

---

## VI. Common Table Expressions (`cte`)

This family audits Common Table Expression usage in MySQL 8.0+.

### 1. `cte.single_ref_materialize`
- **IssueType**: `CTE_SINGLE_REF_MATERIALIZE`
- **Default Severity**: `NOTICE`
- **Trigger**: CTE is referenced only once in the main query but may be materialized into an internal temporary table.
- **Guidance & Troubleshooting**: If the CTE is simple and single-reference, rewrite as a derived table or inline query to facilitate predicate pushdown and condition merging.

### 2. `cte.recursive_no_limit`
- **IssueType**: `CTE_RECURSIVE_NO_LIMIT`
- **Default Severity**: `WARNING`
- **Trigger**: Recursive CTE lacks termination conditions or outer limits.
- **Guidance & Troubleshooting**: Prevents infinite recursion from exhausting CPU and memory. Ensure the recursive base terminates or supply a `LIMIT`.

---

## VII. Table Access & Plan Diagnostics (`table_index`)

This family consumes MySQL native `EXPLAIN` output and metadata to diagnose physical scan inefficiencies.

### 1. `table_index.full_scan`
- **IssueType**: `FULL_TABLE_SCAN`
- **Dependency**: Native EXPLAIN and table metadata.
- **Default Severity**: `INFO` for the small-table path. `ERROR` when the missing-index analysis reports a full scan.
- **Trigger**: The missing-index path can report this issue when native EXPLAIN shows `type = ALL` and analysis identifies a missing index. The small-table path can also report it when EXPLAIN lists no possible index. A known positive table row estimate below `DiagnosticPolicy.Thresholds.LargeTableRows` takes the small-table path. The default threshold is 10,000 rows.
- **Guidance & Troubleshooting**: Review the indexed predicates and the evidence for any suggested index.

### 2. `table_index.poor_selectivity`
- **IssueType**: `POOR_SELECTIVITY`
- **Dependency**: EXPLAIN + Meta (`RequiresExplain`)
- **Default Severity**: `WARNING`
- **Trigger**: Index scan is used, but the `filtered` percentage is extremely low on a large scan count (e.g. scanning 1,000,000 rows to retain 100).
- **Guidance & Troubleshooting**: Poor index selectivity or missing filter columns in the index prefix cause massive table lookups. Add high-selectivity columns to the index.

### 3. `table_index.force_index`
- **IssueType**: `BAD_FORCE_INDEX`
- **Dependency**: EXPLAIN (`RequiresExplain`)
- **Default Severity**: `WARNING`
- **Trigger**: Query explicitly uses `FORCE INDEX` or `USE INDEX` hints.
- **Guidance & Troubleshooting**: Hardcoded hints degrade catastrophically as data distributions change. Prefer index redesign and updating statistics (`ANALYZE TABLE`).

### 4. `table_index.implicit_conversion`
- **IssueType**: `IMPLICIT_CONVERSION`
- **Dependency**: EXPLAIN + Meta (`RequiresExplain`)
- **Default Severity**: `WARNING`
- **Trigger**: Implicit type conversion warnings captured in the execution plan.

---

## VIII. JOIN Dynamic Execution Analysis (`join`)

This family evaluates multi-table join execution paths from native execution plans.

### 1. `join.full_scan`
- **IssueType**: `JOIN_FULL_SCAN`
- **Default Severity**: **`ERROR`**
- **Trigger**: Driven table access type in the join execution plan is `type = ALL`.
- **Guidance & Troubleshooting**: Every row from the driving table forces a full scan of the driven table (e.g. 1,000 outer rows against 100,000 inner rows requires 100,000,000 row inspections). **Create an index on the driven table's join key**.

### 2. `join.driver_table`
- **IssueType**: `BAD_DRIVER_TABLE`
- **Default Severity**: `WARNING` (**Disabled by default** in `DefaultRulePolicy().DisabledRules`; opt in with `RulePolicy.DisabledRules["join.driver_table"] = false`)
- **Trigger**: Driving table scanned row count is significantly larger than driven table total rows (skew ratio exceeds `DriverTableRowRatio = 10`).
- **Guidance & Troubleshooting**: Disabled by default because modern MySQL optimizers reorder `INNER JOIN` automatically and missing indexes or full scans are already diagnosed by `join.no_index`, `join.full_scan`, `join.buffer`, and whole-query cost evaluation. Enable it explicitly if you want heuristic warnings for oversized driving tables (such as forced `STRAIGHT_JOIN` plans).

### 3. `join.buffer`
- **IssueType**: `JOIN_BUFFER_USED`
- **Default Severity**: `WARNING`
- **Trigger**: EXPLAIN Extra contains `Using join buffer (Block Nested Loop / Hash Join)`.
- **Guidance & Troubleshooting**: Tables lack suitable join indexes, forcing chunked memory buffering. Supply join indexes to eliminate buffer fallback.

### 4. `join.no_index`
- **IssueType**: `JOIN_NO_INDEX`
- **Default Severity**: `WARNING`
- **Trigger**: Combined plan and metadata evidence shows join key index coverage is absent.

---

## IX. Sorting & Temporary Tables Dynamic Analysis (`sort_group`)

### 1. `sort_group.filesort`
- **IssueType**: `FILESORT`
- **Default Severity**: `WARNING`
- **Trigger**: EXPLAIN Extra contains `Using filesort`.
- **Guidance & Troubleshooting**: Database cannot leverage index ordering and must sort in memory or temporary disk files. Create a composite index covering `WHERE filter columns + ORDER BY sort columns` to eliminate filesort.

### 2. `sort_group.temp_table`
- **IssueType**: `TEMP_TABLE`
- **Default Severity**: `WARNING`
- **Trigger**: EXPLAIN Extra contains `Using temporary`.
- **Guidance & Troubleshooting**: Internal temporary tables are created for DISTINCT, GROUP BY, or cross-table sorting. Large datasets spill to disk temporary tables; re-index aggregation and grouping keys.

---

## X. Subquery Execution Analysis (`subquery`)

### 1. `subquery.dependent`
- **IssueType**: `DEPENDENT_SUBQUERY`
- **Default Severity**: **`ERROR`**
- **Trigger**: Execution plan contains `DEPENDENT SUBQUERY` (correlated subquery).
- **Guidance & Troubleshooting**: The subquery executes once for every row returned by the outer query (`O(M * N)` complexity). Rewrite as `JOIN` or `EXISTS`.

### 2. `subquery.materialize`
- **IssueType**: `EXPENSIVE_MATERIALIZE`
- **Default Severity**: `WARNING`
- **Trigger**: Subquery is materialized, but the resulting dataset is large and incurs high overhead.

### 3. `subquery.to_join`
- **IssueType**: `SUBQUERY_TO_JOIN`
- **Default Severity**: `INFO`
- **Trigger**: Flags simple positive `IN` / `EXISTS` subqueries that can be rewritten as semi-joins.

### 4. `subquery.no_scalar_subquery`
- **IssueType**: `WHERE_SCALAR_SUBQUERY` / `SELECT_SCALAR_SUBQUERY`
- **Default Severity**: `WARNING`
- **Trigger**: Scalar subqueries in `SELECT` projection list (extracting single values row-by-row).
- **Guidance & Troubleshooting**: Scalar projections risk N+1 query overhead; join with `LEFT JOIN` in a single query instead.

### 5. `subquery.max_nested`
- **IssueType**: `MAX_NESTED_SUBQUERY`
- **Default Severity**: `WARNING`
- **Trigger**: Subquery nesting depth exceeds threshold (default: `MaxNestedSubqueryDepth = 3`).

### 6. `subquery.max_count`
- **IssueType**: `MAX_SUBQUERY_COUNT`
- **Default Severity**: `WARNING`
- **Trigger**: Total subqueries in a single SQL statement exceed threshold (default: `MaxSubqueryCount = 10`).

### 7. `subquery.not_in_null`
- **IssueType**: `NOT_IN_NULLABLE_COLUMN`
- **Default Severity**: `WARNING`
- **Trigger**: Target column in `NOT IN (SELECT col ...)` is defined as nullable in metadata.
- **Guidance & Troubleshooting**: If the subquery result contains even a single `NULL`, the entire `NOT IN` evaluation returns `UNKNOWN`, causing the outer query to return zero rows. Ensure the column is `NOT NULL` or rewrite as `NOT EXISTS`.

---

## XI. Candidate Index Recommendation & Opportunities (Candidate Index & Opportunity)

When running full analysis (`Analyze`), `sql-gunyu` not only executes static and dynamic auditing, but also **actively identifies indexing opportunities** and outputs structured recommendations:

### 1. Structured Issue Flags
- **`FULL_TABLE_SCAN`**: Identifies large tables undergoing full table scans.
- **`COVERING_INDEX_MISSED`**: Triggered when appending a few projection columns eliminates table bookmark lookups.
- **`MISSING_INDEX_BLOCKED`**: Detects unindexed predicates where column types (e.g. `TEXT`/`BLOB`) or data distributions currently block safe index generation.
- **`NOT_SUITABLE_FOR_INDEX`**: Extremely low column cardinality (e.g. status columns with only values 0 and 1) where dedicated indexes provide no benefit.

### 2. Candidate Index Generation & Cost Modeling
For tables where indexing is beneficial, the engine outputs DDL ready for production evaluation:
```sql
CREATE INDEX idx_status_created_at ON orders (status, created_at);
```
And returns detailed metrics in the report's `Opportunities` / `Suggestions` fields:
- **Columns** use the leftmost prefix for lookups. For simple `ORDER BY ... LIMIT` queries with positive `IN` filters, the model also compares an index that places the ordering keys before the `IN` keys to allow an ordered scan to stop early.
- **Covering**: Indicates whether the index provides covering index benefits.
- **Cost Reduction Ratio**: Modeled cost comparison before and after indexing (e.g. an estimated 85% cost reduction).

When the candidate plan prices LooseScan lookups from a matching-row bound
without evidence for the distinct keys after filtering, `Analyze` keeps the
independent what-if comparison in the assessment. The recommendation is
advisory only and omits quantified benefit and index DDL.

The same policy applies to a FirstMatch driver with deferred ancestor bindings
when a nonunique `ref` lookup uses an average or fallback fanout for probes
whose incoming key distribution is unknown.
