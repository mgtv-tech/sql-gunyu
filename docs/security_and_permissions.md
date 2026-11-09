<!--
Copyright 2026 The SQL-GunYu Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

# Production Security and Permission Boundaries Reference

This document is intended for platform architects, system administrators, database administrators (DBAs), and security auditing teams adopting `sql-gunyu`. It provides a detailed specification of **minimum privilege configurations**, **execution safety boundaries**, **data privacy protection mechanisms**, and **high-load protection strategies** when connecting the engine to production databases.

---

## 1. Core Security Principles

`sql-gunyu` adheres to three primary engineering safety principles:

1. **Strictly Read-Only**:
   - The engine's dynamic analysis path only reads required data dictionary metadata, statistics, and read-only execution plans.
   - Execution of any business DML or DDL is strictly prohibited; the engine never modifies online data or schemas during analysis.
2. **Principle of Least Privilege**:
   - Database accounts connecting to production environments only require read-only and dictionary query privileges.
   - Granting any write privileges (`INSERT`, `UPDATE`, `DELETE`, `DROP`, `ALTER`, etc.) or superuser roles (such as MySQL `SUPER` or PostgreSQL `SUPERUSER`) is strictly forbidden.
3. **Controlled Overhead & Low Intrusion**:
   - All database interactions are strictly bounded by explicit context timeouts (`context.Context`).
   - The engine employs multi-tier caching, concurrency de-duplication (Singleflight), and bounded range sampling to prevent performance spikes or jitter on production databases.

---

## 2. Minimum Privilege Account Configurations

### 2.1 MySQL Account Privilege Specification

During dynamic analysis on MySQL, `sql-gunyu` collects table schemas (`SHOW CREATE TABLE`), data dictionaries (`information_schema`), index statistics (`mysql.innodb_index_stats`), and executes side-effect-free `EXPLAIN` queries.

#### Required Privilege Matrix

| Privilege | Scope | Purpose & Necessity |
|---|---|---|
| `SELECT` | Target business database / tables | Used to run `EXPLAIN` plan analysis and read bounded sample ranges when sampling is enabled |
| `SELECT` | `information_schema.*` | Reads table row counts, column types, index definitions, partition configs, and MySQL 8.0 histograms |
| `SELECT` | `mysql.innodb_index_stats` | Reads persistent InnoDB index cardinality statistics (if unavailable, automatically falls back to estimation mode) |
| `SHOW VIEW` | Target business database / tables | If the analyzed SQL involves views, reads view definitions to resolve underlying base tables |
| `PROCESS` | Global `*.*` | Reads global system variables (such as `innodb_stats_persistent`, optimizer switches, etc.) |

#### Provisioning SQL Template

We recommend provisioning a dedicated read-only account for the audit service (illustrated below with business database `app_db` and read-only user `sqlgunyu_reader`):

```sql
-- 1. Create dedicated read-only user
CREATE USER 'sqlgunyu_reader'@'10.%.%.%' IDENTIFIED BY 'YourStrongPasswordHere';

-- 2. Grant global configuration view privilege (PROCESS only; NEVER grant SUPER or ALL)
GRANT PROCESS ON *.* TO 'sqlgunyu_reader'@'10.%.%.%';

-- 3. Grant query and view definition inspection on target business database
GRANT SELECT, SHOW VIEW ON `app_db`.* TO 'sqlgunyu_reader'@'10.%.%.%';

-- 4. Grant read privilege on persistent index statistics dictionary (Recommended for MySQL 5.6+)
GRANT SELECT ON mysql.innodb_index_stats TO 'sqlgunyu_reader'@'10.%.%.%';

-- 5. Flush privileges
FLUSH PRIVILEGES;
```

> **Important**:
> - Never grant `UPDATE`, `DELETE`, `INSERT`, `CREATE`, `DROP`, `ALTER`, `RELOAD`, `SHUTDOWN`, `SUPER`, or `GRANT OPTION`.
> - Restrict incoming connections to the specific internal IP addresses running `sql-gunyu` via network firewalls or security groups.

---

### 2.2 PostgreSQL Account Privilege Specification

During PostgreSQL analysis, `sql-gunyu` queries system catalog tables (`pg_catalog.*`), statistics views (`pg_stats`), and executes side-effect-free parameterized `EXPLAIN` statements.

#### Required Privilege Matrix

| Role / Privilege | Scope | Purpose & Necessity |
|---|---|---|
| `USAGE` | Target Schema (e.g., `public`, `app`) | Allows access to object definitions within the schema |
| `SELECT` | Target business tables | Allows running `EXPLAIN` to retrieve query execution plans and fundamental metadata |
| `SELECT` / Default Access | `pg_catalog.*` / `pg_stats` | Reads table schemas, column attributes, index operator classes, maintenance states, and selectivity statistics |
| `EXECUTE` | HypoPG extension functions (Optional) | Required only when HypoPG virtual index evaluation is enabled, allowing in-session hypothetical index probing calls |

#### Provisioning SQL Template

Illustrated below with business schema `app_schema` and read-only role `sqlgunyu_pg_reader`:

```sql
-- 1. Create dedicated restricted login role
CREATE ROLE sqlgunyu_pg_reader WITH LOGIN PASSWORD 'YourStrongPasswordHere' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;

-- 2. Grant USAGE on the target schema
GRANT USAGE ON SCHEMA app_schema TO sqlgunyu_pg_reader;

-- 3. Grant SELECT on target tables (to support EXPLAIN and metadata queries)
GRANT SELECT ON ALL TABLES IN SCHEMA app_schema TO sqlgunyu_pg_reader;

-- 4. Ensure future tables also inherit SELECT privileges (Optional but recommended)
ALTER DEFAULT PRIVILEGES IN SCHEMA app_schema GRANT SELECT ON TABLES TO sqlgunyu_pg_reader;

-- 5. Set session timeouts and defensive resource limits
ALTER ROLE sqlgunyu_pg_reader SET statement_timeout = '3s';
ALTER ROLE sqlgunyu_pg_reader SET lock_timeout = '1s';
```

> **Security Notes on the HypoPG Virtual Index Extension**:
> - HypoPG creates hypothetical index nodes purely in the **memory** of the current session. It produces no physical disk I/O, does not modify system catalogs, and does not alter physical indexes.
> - As soon as the connection closes or the session is reset, virtual indexes are discarded immediately without impacting any concurrent business sessions.

---

## 3. Execution Safety Guarantees & Isolation Mechanisms

### 3.1 Strict Read-Only EXPLAIN, Never Use ANALYZE

In database analysis, `EXPLAIN` and `EXPLAIN ANALYZE` differ fundamentally:

- **`EXPLAIN`**: The database query optimizer computes estimated costs and constructs a hypothetical physical operator tree **without executing the underlying operators**.
- **`EXPLAIN ANALYZE`**: In PostgreSQL or MySQL 8.0+, `EXPLAIN ANALYZE` **actually executes the query** to collect real runtime metrics. **If an `UPDATE`, `DELETE`, or `INSERT` statement is passed, it will be executed and will modify production data!**

**`sql-gunyu` Source-Code Level Safety Guarantees**:

1. **PostgreSQL**: The underlying executor (`pkg/postgresql/explain/executor.go`) fixes the query prefix as a constant:
   ```go
   const ExplainPrefix = "EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE) "
   ```
   The engine explicitly omits the `ANALYZE` option, eliminating execution side effects at the code level.
2. **MySQL**: The engine only issues `EXPLAIN FORMAT=JSON <SQL>` or `EXPLAIN <SQL>`, never concatenating an `ANALYZE` directive.

### 3.2 Zero Business SQL Execution Guarantee

Regardless of whether caller input is a query or a high-risk data modification statement (e.g., `DELETE FROM orders WHERE status = 0`):

- The processing pipeline strictly proceeds as: **Lexical/syntactic AST parsing -> Extract table names and join predicates -> Construct read-only EXPLAIN request -> Query dictionary metadata**.
- The codebase **contains no code branches** that invoke `db.Exec(userSQL)` or any equivalent call that could execute caller-provided SQL statements.

### 3.3 Legal Nature and Execution Isolation of Recommendations

Analysis reports generated by `sql-gunyu` contain two types of optimization advice:
1. **Candidate Index Suggestions**: E.g., `CREATE INDEX idx_xxx ON ...`.
2. **Equivalent SQL Rewrites**: Rewritten queries addressing anti-patterns such as subqueries or implicit type conversions.

**Core Design Contract**:
- Optimization advice is strictly defined in the contract as a **self-contained approved proposal, NOT an execution grant**.
- `sql-gunyu` provides no functionality to automatically execute DDL, rewrite live traffic, or trigger schema changes. All recommendations must be reviewed and manually applied by engineers or DBAs through standard change management workflows.

---

## 4. Data Privacy and Sampling Boundaries

### 4.1 Why Is Sampling Needed?

In the absence of complete statistics or histograms, the engine needs local distribution characteristics to accurately evaluate:
- The Number of Distinct Values (NDV) for predicate columns;
- Prefix column selectivity and cardinality for composite index candidates;
- Data skewness, used to determine the optimal leading column order in composite indexes.

### 4.2 Controlled and Bounded Sampling (Non-Full Table Scan)

`sql-gunyu` implements a bounded range sampling algorithm (`pkg/mysql/db/sampler.go`) aligned with internal MySQL sampling logic:

1. **Index-Key Bounded Probing**: Samples are anchored using primary keys or unique index ranges, strictly forbidding unindexed full-table scans.
2. **Constant Sampling Overhead**: Each sampling probe limits scanned pages (default: `DefaultSamplePages = 20`) or a bounded row count (default: `DefaultSampleRangeSize = 1000` rows) with strict `LIMIT` clauses.
3. **Histogram Preference**: In MySQL 8.0+ or PostgreSQL environments, the engine prefers reading system histograms and Most Common Values (MCVs) from `information_schema.column_statistics` or `pg_stats`, avoiding direct table queries whenever possible.

### 4.3 Zero Data Persistence and In-Memory Lifecycle

1. **Purely In-Memory Calculation**: Sampled rows are held only in ephemeral heap memory of the application process to compute distinct counts and distribution. Once computed, references are released immediately for Go runtime garbage collection (GC).
2. **No Physical Persistence**: `sql-gunyu` never writes business rows to disk, local logs, temporary tables, or any persistent medium.
3. **No Row Details in Reports**: The resulting `AuditReport` struct and serialized JSON output contain only abstracted metadata identifiers (schema, table, column names), estimated metrics, and model costs—**never raw business row data**.

---

## 5. High-Load Protection & Production Stability

When connecting to production databases for secondary analysis, safeguarding primary database availability is the highest priority. `sql-gunyu` incorporates comprehensive circuit-breaking and load protection mechanisms:

### 5.1 Full-Pipeline Context Timeout Control

All operations dispatched to the database (metadata queries, `EXPLAIN`, sampling) strictly enforce caller-provided `context.Context` bounds:

```go
// Recommended production invocation pattern: set an explicit context timeout
ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
defer cancel()

report, err := agent.Analyze(ctx, userSQL)
```

- When context times out (e.g., 2 seconds), the underlying driver sends an interrupt or terminates the connection.
- Prevents slow queries or complex `EXPLAIN` calls from hanging in connection pools or accumulating long transactions.

### 5.2 Multi-Tier Caching & Singleflight Request Coalescing

To shield data dictionaries from sudden query spikes under high-concurrency auditing scenarios, the engine implements a tiered cache hierarchy (`TableInfoLayeredCache`):

1. **Table Metadata Caching**: Table structures, column information, index definitions, and partitioning details are cached in memory to avoid redundant queries to `information_schema`.
2. **Singleflight Request Merging**: When concurrent goroutines analyze SQL queries referencing the same table simultaneously, metadata queries for that table are coalesced into a single database round trip, preventing cache stampedes and dictionary lock contention.
3. **Read-Only Protection & Defensive Copies**: Metadata retrieved from the cache is transferred via deep copies or immutable structures within the optimizer to prevent concurrent dirty reads.

### 5.3 Sampling Degradation & Circuit Breaking

Dynamic sampling is aborted and safely degraded under any of the following conditions:
- The table is excessively large and lacks a suitable numeric index anchor;
- Sampling query latency exceeds the configured tolerance threshold;
- The database returns an insufficient privileges error (`permission denied`);
- Database connectivity degrades or high load is detected.

Upon degradation, the optimizer falls back to coarse `TABLE_ROWS` estimates or pure static rules, marking the analysis status as `AnalysisStatusPartial`. It never hangs caller operations or retries aggressively against a loaded database.

### 5.4 Optimizer Search Space Budgeting

During candidate index generation for complex queries involving 5 or more joined tables, the combinatorial index search space can grow exponentially.

The `sql-gunyu` optimizer implements strict time budgets and search pruning (`internal/analysisreport/budget.go`) that cap the maximum candidate combinations evaluated per analysis (e.g., at 100 combinations), safeguarding host CPU and memory resources against exhaustion.

---

## 6. Production Onboarding Security Checklist

Before connecting `sql-gunyu` to a production database, verify each item on the checklist below:

- [ ] **Account Privilege Audit**: Verify that the database user **has not been granted** any DML write privileges (`INSERT`, `UPDATE`, `DELETE`) or administrative DDL privileges.
- [ ] **Network Isolation**: Verify that database firewalls and security groups allow traffic only from authorized audit service IPs, disallowing public Internet exposure.
- [ ] **Read Replica Preference**: Direct `sql-gunyu` data sources to **read replicas** whenever available, eliminating operational interference with the primary database.
- [ ] **Enforced Timeout Configuration**: Confirm that the client application passes a `context.WithTimeout` (recommended: ≤ 3 seconds) when initializing the `Agent` or calling `Analyze`.
- [ ] **Database-Side Safety Bounds**: Configure session-level statement timeouts for the audit account on the database side (e.g., MySQL `max_execution_time = 3000`, PostgreSQL `statement_timeout = '3s'`).
- [ ] **Version Compatibility Check**: Ensure the target database version is officially supported (MySQL 5.6, 5.7, 8.0+; PostgreSQL 16, 17).
