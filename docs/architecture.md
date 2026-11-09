# SQL GunYu Architecture Whitepaper

> **Version**: v1.0  
> **Scope**: `sql-gunyu` core analysis engine, MySQL/PostgreSQL dialect implementations, and higher-level integrations  
> **Core Mission**: High-performance SQL static auditing, root-cause diagnostics, and whole-query advisory optimization engine for production environments (Advisory & Analytical Optimizer)

---

## Table of Contents

- [1. Executive Summary & Design Philosophy](#1-executive-summary--design-philosophy)
  - [1.1 System Positioning: Advisory Optimizer vs. Kernel CBO](#11-system-positioning-advisory-optimizer-vs-kernel-cbo)
  - [1.2 The Four Core Design Pillars](#12-the-four-core-design-pillars)
  - [1.3 Core Scenarios and Operational Boundaries](#13-core-scenarios-and-operational-boundaries)
- [2. System Topology & Architectural Layering](#2-system-topology--architectural-layering)
  - [2.1 Four-Tier Architecture Topology](#21-four-tier-architecture-topology)
  - [2.2 Module Responsibilities & Contracts](#22-module-responsibilities--contracts)
  - [2.3 Dynamic Capability Negotiation Protocol](#23-dynamic-capability-negotiation-protocol)
- [3. End-to-End Analysis Pipeline](#3-end-to-end-analysis-pipeline)
  - [3.1 Pipeline Flowchart](#31-pipeline-flowchart)
  - [3.2 Stage Breakdown (Stages 1 through 6)](#32-stage-breakdown-stages-1-through-6)
- [4. Core Algorithms & Internal Mechanics](#4-core-algorithms--internal-mechanics)
  - [4.1 Composite Index Design Algorithm (The ESRO Rule)](#41-composite-index-design-algorithm-the-esro-rule)
  - [4.2 Whole-Query What-If Cost Model](#42-whole-query-what-if-cost-model)
  - [4.3 Diagnostic Coordinator & Root-Cause Attribution](#43-diagnostic-coordinator--root-cause-attribution)
- [5. Multi-Dialect Architecture & Extensibility](#5-multi-dialect-architecture--extensibility)
  - [5.1 MySQL vs. PostgreSQL Engine Comparison](#51-mysql-vs-postgresql-engine-comparison)
  - [5.2 Dialect Adaptation Guide](#52-dialect-adaptation-guide)
- [6. Production Safety, Determinism & Concurrency](#6-production-safety-determinism--concurrency)
  - [6.1 Sandbox Isolation & Read-Only Safety](#61-sandbox-isolation--read-only-safety)
  - [6.2 Determinism Guarantees](#62-determinism-guarantees)
  - [6.3 Concurrency Control & Memory Safety](#63-concurrency-control--memory-safety)
- [7. Future Roadmap](#7-future-roadmap)

---

## 1. Executive Summary & Design Philosophy

### 1.1 System Positioning: Advisory Optimizer vs. Kernel CBO

Inside traditional relational databases (such as MySQL and PostgreSQL), the built-in **Cost-Based Optimizer (Kernel CBO)** is a closed-loop engine for query execution. Its primary objective is: **given existing physical schemas and existing indexes, find a physical execution plan that minimizes resource consumption (How to execute)**. It does not flag anti-patterns in the SQL text, nor does it recommend creating missing indexes.

`sql-gunyu` does not execute physical SQL queries. Instead, it serves as an **external advisor engine**:
- **Static Quality Gate**: In development and CI/CD pipelines, audits SQL anti-patterns offline in milliseconds based on Abstract Syntax Tree (AST) analysis.
- **Dynamic Root-Cause Diagnostics**: In testing and production governance, combines native execution plans (`EXPLAIN`), catalog metadata, and cardinality statistics to identify the fundamental cause of slow queries.
- **Index Recommendation & What-If Evaluation**: Simulates candidate virtual indexes within a whole-query cost model, estimating relative cost reductions and delivering production-ready, semantically equivalent DDL recommendations.

```text
┌─────────────────────────────────────────────────────────────────────────────┐
│                    Database Kernel Optimizer (Kernel CBO)                    │
│                                                                             │
│  Input : Single SQL + existing physical indexes + catalog statistics        │
│  Goal  : Find the lowest-cost physical operator tree (Volcano / Hypergraph) │
│  Scope : Closed execution; ensures query completes; no advice/index design  │
└──────────────────────────────────────┬──────────────────────────────────────┘
                                       │ Emits Native EXPLAIN plan & engine cost
                                       ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│               sql-gunyu Advisory Optimizer (pkg/analysis & core)            │
│                                                                             │
│  Input : SQL text + AST + native EXPLAIN + catalog metadata & sample stats   │
│  Goal  : 1. Diagnose root causes (anti-patterns / plan breakdowns)          │
│          2. Design optimal composite & covering indexes                     │
│          3. Whole-query What-If evaluation (validate cost reductions)       │
│  Scope : Open advisory; preserves SQL semantics; emits deterministic DDL    │
└─────────────────────────────────────────────────────────────────────────────┘
```

---

### 1.2 The Four Core Design Pillars

1. **Semantic Preservation First**
   - Optimization advice must never compromise the original business semantics of SQL queries.
   - Strictly obeys three-valued logic, `NULL` boundaries, outer-join preserved rows, predicate pushdown constraints, `DISTINCT` / `GROUP BY` deduplication, subquery correlation, non-deterministic ordering when `ORDER BY` is omitted, and DML locking scope.
   - If semantic equivalence cannot be formally proven, the engine refrains from emitting recommendations and provides an explicit explanation.

2. **Strict Evidence Separation**
   - **AST Facts**: Structural facts proven solely by SQL text (e.g., `SELECT *`, column-wrapped expressions, unindexed joins).
   - **Plan Facts**: Physical access paths confirmed by native `EXPLAIN` (e.g., `ALL` table scans, `Using filesort`, Hash Join).
   - **Statistical Inferences**: Selectivity and cost projections derived from metadata, NDV (cardinality), and controlled sampling.
   - Statistical inferences must never be presented as AST facts, and physical execution operators must never be claimed without native plan evidence.

3. **Whole-Query Global What-If Analysis**
   - Avoid local greedy optimizations. An index that speeds up a single table filter may invert join orders or break streaming pipelines in multi-table queries.
   - Evaluates baseline vs. candidate within a **unified cost metric and identical scope**, recommending an index only when the overall whole-query cost reduction exceeds rigorous thresholds.

4. **Zero-Impact Production Safety**
   - **Read-Only Operation**: Executes only metadata discovery queries and read-only `EXPLAIN` (**never with `ANALYZE`**).
   - **Zero Schema Mutation**: Never executes user DDL/DML, and never applies recommended indexes automatically.
   - **Deterministic & Stateless**: No temporal dependencies, unseeded randomness, or map iteration nondeterminism.

---

### 1.3 Core Scenarios and Operational Boundaries

| Scenario | Deployment Form | Dependencies | Primary Output |
| :--- | :--- | :--- | :--- |
| **CI/CD Quality Gate** | CLI / Static scanner | Purely offline, zero database connections | Blocks syntax errors, `SELECT *`, functions on index columns, unbounded DML |
| **Slow Query APM** | Background service / Worker | Read-only connection to replica/staging | Root-cause diagnosis, driving-table analysis, composite index recommendations |
| **DBA Governance Workflow** | Auditing microservice | Read-only production replica | Production-grade `CREATE INDEX` DDL, redundancy & prefix-shadowing detection |
| **Local Development** | CLI tool / IDE plugin | Local developer container / offline mock | Instant anti-pattern feedback, query complexity metrics |

---

## 2. System Topology & Architectural Layering

### 2.1 Four-Tier Architecture Topology

```text
 ┌──────────────────────────────────────────────────────────────────────────────┐
 │                      Application Layer (Delivery & Clients)                  │
 │   CI/CD Quality Gate    Slow Query APM    Developer CLI    DBA Automation    │
 └──────────────────────────────────────┬───────────────────────────────────────┘
                                        │ (Calls Unified Agent Contract)
                                        ▼
 ┌──────────────────────────────────────────────────────────────────────────────┐
 │             Core Contract Layer (pkg/analysis - Engine-Neutral)              │
 │                                                                              │
 │   ┌───────────────────────┐  ┌───────────────────────┐  ┌────────────────┐   │
 │   │     Agent Interface   │  │ Capability Negotiation│  │ VersionProfile │   │
 │   └───────────────────────┘  └───────────────────────┘  └────────────────┘   │
 │   ┌───────────────────────┐  ┌───────────────────────┐  ┌────────────────┐   │
 │   │ Canonical AuditReport │  │   Issue / Suggestion  │  │  Cost Contract │   │
 │   └───────────────────────┘  └───────────────────────┘  └────────────────┘   │
 └──────────────┬───────────────────────────────────────────────┬───────────────┘
                │                                               │
                ▼ (Engine Driver Adaptation)                    ▼
 ┌──────────────────────────────┐               ┌──────────────────────────────┐
 │   MySQL Engine (pkg/mysql)   │               │ PostgreSQL Engine (pkg/pg)   │
 │                              │               │                              │
 │ • TiDB SQL Parser & Binder   │               │ • pg_query_go (CGO) Parser   │
 │ • JSON/Tabular EXPLAIN Map   │               │ • JSON Plan Tree Decoder     │
 │ • Catalog & Adaptive Sampler │               │ • Catalog & pg_stats Extract │
 │ • Static / Dynamic Rules     │               │ • Static / Dynamic / DDL Rule│
 │ • Diagnostic Coordinator     │               │ • HypoPG Virtual Provider    │
 │ • Shadow Cost Model          │               │ • Internal Cost Model        │
 │ • Composite Index Designer   │               │ • Specialized Index (GIN/etc)│
 └──────────────┬───────────────┘               └──────────────┬───────────────┘
                │                                              │
                └───────────────────────┬──────────────────────┘
                                        │
                                        ▼
 ┌──────────────────────────────────────────────────────────────────────────────┐
 │                      Shared Foundation Layer                                 │
 │     pkg/i18n (Locales)     internal/cache (Singleflight)    pkg/util (Sets)  │
 └──────────────────────────────────────────────────────────────────────────────┘
```

---

### 2.2 Module Responsibilities & Contracts

1. **Core Contract (`pkg/analysis`)**:
   - Declares the engine-neutral `Agent` interface:
     ```go
     type Agent interface {
         Engine() Engine
         ServerVersion() ServerVersion
         VersionProfile() VersionProfile
         Capabilities() []CapabilityStatus

         Explain(context.Context, string, ...RequestOption) (*ExplainResult, error)
         Analyze(context.Context, string, ...RequestOption) (*AnalyzeResult, error)
         AnalyzeStatic(context.Context, string, ...RequestOption) (*AnalyzeResult, error)

         InvalidateTableInfoCache(schemaName, tableName string)
         InvalidateTableCacheAll(schemaName, tableName string)
         Close()
     }
     ```
   - Standardizes the `AuditReport` schema across MySQL and PostgreSQL.
2. **Dialect Engines (`pkg/mysql` & `pkg/postgresql`)**:
   - Provide concrete parsers, plan extractors, catalog providers, and rule evaluation logic.
   - Rules must strictly consume immutable AST, plan, and metadata snapshots provided by the pipeline; rules are prohibited from initiating separate network or DB I/O.
3. **Localization (`pkg/i18n` & `locales/`)**:
   - English is embedded in Go source code as canonical messages.
   - Translations are loaded dynamically from TOML files, allowing per-request language overrides via `WithLanguage("zh-CN")`.

---

### 2.3 Dynamic Capability Negotiation Protocol

To handle database version variations, restricted permissions, and optional extensions, `sql-gunyu` employs a **Dynamic Capability Negotiation Protocol**:

```text
 ┌────────────────────────────────────────────────────────────────────────────┐
 │ CapabilityID                 Support State             Degradation Path    │
 │ ────────────────────────────────────────────────────────────────────────── │
 │ • PARSER                    ► SUPPORTED               ► Standard AST parse │
 │ • JSON_EXPLAIN              ► SUPPORTED / DEGRADED    ► Fallback to text   │
 │ • EXTENDED_STATISTICS       ► DEGRADED / UNAVAILABLE  ► Fallback to single │
 │ • HYPOPG                    ► UNAVAILABLE             ► Internal cost model│
 │ • SAMPLES                   ► DEGRADED (Disabled)     ► Sampling disabled  │
 └────────────────────────────────────────────────────────────────────────────┘
```

---

## 3. End-to-End Analysis Pipeline

```text
  SQL Input ──► [Stage 1: Parsing & Binding] ──► AST & Query Blocks
                       │
                       ▼
            [Stage 2: Static AST Auditing] ──► Static Issues (CI Exit point)
                       │
                       ▼
            [Stage 3: Evidence Extraction] ──► Plan, Catalog, Statistics
                       │
                       ▼
            [Stage 4: Diagnostic Coordination] ──► Noise reduction & Root-Cause
                       │
                       ▼
            [Stage 5: Candidate Search & What-If] ──► Index design & Whole-query cost
                       │
                       ▼
            [Stage 6: Multi-lingual Aggregation] ──► Standard AuditReport
```

### 3.1 Stage Breakdown

1. **Stage 1: Parsing & Semantic Binding**: Builds AST, identifies query blocks (Derived, CTE, UNION, Subqueries), and resolves unqualified column references to physical relations while respecting alias shadowing.
2. **Stage 2: Static AST Auditing**: Inspects syntax for anti-patterns (`SELECT *`, functions on filter columns, unindexed joins, hazardous DML). Operates completely offline.
3. **Stage 3: Runtime Evidence Extraction**: Fetches read-only `EXPLAIN` output, queries schema definitions, and extracts column cardinalities and page distributions.
4. **Stage 4: Diagnostic Coordination**: Eliminates alarm floods by correlating downstream symptoms with foundational root causes (e.g., implicit type casting vs. full-table scan).
5. **Stage 5: Candidate Search & What-If**: Designs optimal composite index configurations (ESRO rule), calculates baseline vs. candidate costs, and admits recommendations that exceed benefit thresholds.
6. **Stage 6: Multi-lingual Aggregation**: Interpolates contextual parameters into localized message templates, performs deterministic stable sorting, and builds the final `AuditReport`.

---

## 4. Core Algorithms & Internal Mechanics

### 4.1 Composite Index Design Algorithm (The ESRO Rule)

Composite index column sequencing follows the **ESRO Rule** to maximize B+Tree seek and scan efficiency:

```text
 ┌────────────────────────────────────────────────────────────────────────┐
 │                   The ESRO Index Ordering Principle                    │
 │                                                                        │
 │  1. Equality Columns (E)                                               │
 │     Place '=' and '<=>' predicates first to narrow B+Tree search leaf. │
 │                                                                        │
 │  2. Selectivity / Range Columns (S/R)                                  │
 │     Place '>', '<', 'BETWEEN', 'LIKE prefix%' range predicates next.   │
 │     (B+Tree range scans terminate composite index lookups for tails).  │
 │                                                                        │
 │  3. Order / Grouping Columns (O)                                       │
 │     Append ORDER BY / GROUP BY columns to avoid "Using filesort".      │
 │                                                                        │
 │  4. Covering / Overlap Columns (Covering)                              │
 │     Append remaining high-frequency projection columns to achieve      │
 │     Index-Only Scan, eliminating table lookup roundtrips.              │
 └────────────────────────────────────────────────────────────────────────┘
```

The engine also performs **Redundancy and Prefix-Shadowing Detection**:
- If `(a, b)` already exists, the engine will never recommend creating `(a)`.
- If recommending `(a, b, c)`, the report explicitly marks existing `(a, b)` as **Superseded**.

---

### 4.2 Whole-Query What-If Cost Model

Local optimizations can lead to global regressions. `sql-gunyu` computes the holistic composite cost:

$$\text{WholeQueryCost} = \sum_{t \in \text{Tables}} \text{AccessCost}(t) + \sum_{j \in \text{Joins}} \text{JoinCost}(j) + \sum_{s \in \text{Subqueries}} \text{SubqueryCost}(s) + \text{SortCost} + \text{MaterializeCost}$$

Recommendations are admitted if and only if:
$$\text{Relative Benefit} = \frac{\text{BaselineCost} - \text{CandidateCost}}{\text{BaselineCost}} \ge \text{Threshold}$$
and no adjacent query blocks experience performance degradation.

---

### 4.3 Diagnostic Coordinator & Root-Cause Attribution

The coordinator models findings as a Directed Acyclic Graph (DAG) of causality:

```text
  [Root Cause: Column Implicit Type Conversion (TYPE_MISMATCH)]
                                │
                                ▼ (Causes optimizer to discard existing index)
  [Plan Symptom: Optimizer falls back to ALL Table Scan]
                                │
                                ▼ (Exceeds join memory threshold)
  [Secondary Symptom: Spills into Using join buffer (hash join)]
```

The coordinator elevates `TYPE_MISMATCH` to **CRITICAL**, suppresses or demotes downstream join buffer warnings, and prevents generating useless index recommendations before data types are aligned.

---

## 5. Multi-Dialect Architecture & Extensibility

### 5.1 MySQL vs. PostgreSQL Engine Comparison

| Dimension | MySQL Engine (`pkg/mysql`) | PostgreSQL Engine (`pkg/postgresql`) |
| :--- | :--- | :--- |
| **Parser** | Pure Go (TiDB Parser), **zero CGO** | `pganalyze/pg_query_go` (libpg_query CGO) |
| **Supported Versions** | MySQL 5.6, 5.7, 8.0, 8.4+ | PostgreSQL 16, 17+ |
| **Plan Decoder** | `FORMAT=JSON` & Traditional text | JSON plan tree |
| **Catalog Provider** | `information_schema`, InnoDB stats | System catalogs (`pg_class`, `pg_stats`) |
| **What-If Evaluation** | Built-in Shadow Cost Engine | Dual-mode: Native HypoPG + Internal model |
| **Advanced Rules** | Prefix truncation, join buffer spills | GIN/BRIN/Partial index rules, DDL locks |

---

### 5.2 Dialect Adaptation Guide

To contribute support for a new database (e.g., TiDB, OceanBase, MariaDB, SQLite):
1. **Package Setup**: Create `pkg/<dialect>/`.
2. **Implement `Agent`**: Fulfill the lifecycle and analysis methods defined in `pkg/analysis/agent.go`.
3. **Implement Parser & Binder**: Map SQL text to standard query blocks.
4. **Implement ExplainDecoder**: Decode the engine's JSON or textual execution plans.
5. **Implement MetadataProvider**: Extract relation schemas and index definitions.
6. **Register I18N**: Add corresponding translation files under `locales/<dialect>/`.

---

## 6. Production Safety, Determinism & Concurrency

### 6.1 Sandbox Isolation & Read-Only Safety

- **Strict Read-Only Grants**: Requires only read privileges (`SELECT, PROCESS, SHOW VIEW` on MySQL). Absolutely no DDL/DML write access is requested or used.
- **Safe EXPLAIN Only**: Execution plans are strictly inspected **without `ANALYZE`**, guaranteeing that slow queries are never executed during analysis.
- **Data Privacy**: The engine inspects schemas and cardinalities, never persisting or logging raw business data rows.

### 6.2 Determinism Guarantees

- **Stateless Analysis**: Outputs depend solely on explicit inputs (SQL text, plan, metadata).
- **Iteration Normalization**: All Go map iterations are normalized via stable sorting before output construction, ensuring byte-level deterministic reports across consecutive runs.

### 6.3 Concurrency Control & Memory Safety

- **Singleflight Catalog Cache**: Concurrent analyses for the same table coalesce into a single metadata query via `singleflight`.
- **Copy-on-Write**: What-If candidate evaluations operate strictly on immutable metadata snapshots and shallow shadow copies, guaranteeing data race safety (`go test -race`).

---

## 7. Future Roadmap

1. **Semantic SQL Rewrite Engine**: Proactively rewrite inefficient SQL constructs (deep paging, `NOT IN` subqueries, non-SARGable clauses) into high-performance, semantically equivalent variants.
2. **Workload-Level Index Selection**: Multi-query global index optimization under storage and write-budget constraints.
3. **Distributed DB Adaptations**: First-class support for TiDB, OceanBase, and cloud-native databases.
4. **LLM Diagnostic Integration**: Augmented natural-language explanations and interactive governance suggestions powered by large language models.
