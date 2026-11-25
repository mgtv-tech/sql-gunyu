# Whole-Query Optimizer & Cost-Driven Index Recommendation Refactor

This directory consolidates the theoretical design specifications, implementation technical reference and code review remediation records, and qualification verification matrices for the **MySQL Whole-Query Optimizer & Cost-Driven Index Recommendation** initiative.

---

## 1. Background & Core Objectives

In complex production SQL workloads (such as analytical dashboards and reporting queries with multi-level correlated subqueries, `EXISTS`, and `ORDER BY ... LIMIT` pagination), traditional heuristic recommendations or isolated single-table distinct-ratio vetoes often produce suboptimal or invalid recommendations (e.g., adding unhelpful filter columns, failing to leverage index ordering to eliminate filesort, or miscalculating inner probe early-stop work).

This initiative systematically refactors and hardens the whole-query cost engine to achieve:
1. **Accurate Cost Modeling for Correlated Subqueries & Semijoins**: Support outer-driven nested parameterized `EXISTS` probes alongside a unified semijoin IR/operator pipeline (`semijoin_ir.go`, `semijoin_operators.go`, `semijoin_loose_scan.go`), distinguishing full materialization from ordered streaming probes via `ScopedObservedEvidence`.
2. **Order Property Preservation & Early-Stopping**: Compare full scans against order-first Top-N streaming scans (`LIMIT + OFFSET`) under a consistent physical design, accounting for single-table, multi-table, and post-WHERE root operator order preservation (`post_where_finalize.go`).
3. **Eliminating Query-Shape Specialization & Hardening Runtime Caches**: Eradicate hardcoded specialization on case IDs, table/column names, or fixed 3-table archetypes; enforce bounded/singleflight metadata and sampling caches, DB-connection/cost latency separation (`PreparedAnalysis`), and soak-test observability.
4. **Data-Contract & Evidence-Driven Verification**: Drive index recommendations and cost assertions across a 72-group, 155-scenario matrix backed by falsifiable independent facts and paired positive/negative cases.

---

## 2. Document Navigation

The documentation is organized into four core packages:

| Document | Purpose & Scope | Key Contents |
|---|---|---|
| [📐 DESIGN.md](DESIGN.md) | **Core Theoretical Design Specification** | • Correlated subquery, ordering, and LIMIT cost modeling (SQ09 motivating design)<br/>• Physical order properties, candidate retention, and early-stopping work estimation<br/>• Bounded semijoin normalization and enumeration mathematical models |
| [🛠️ IMPLEMENTATION.md](IMPLEMENTATION.md) | **Implementation Technical Reference & Audit Ledger** | • Architectural boundaries, unified semijoin IR/operators, and `ScopedObservedEvidence`<br/>• Bounded layered metadata/sample caches, `PreparedAnalysis` latency isolation, and soak harness<br/>• Reconciled code review remediation ledger and multi-version/offline verification status |
| [📋 REVIEW.md](REVIEW.md) | **Code Review & Audit Snapshot (2026-11-24)** | • Point-in-time working-tree review snapshot (with 2026-11-25 delta note)<br/>• Generalization, anti-pattern prevention, and edge-case boundary analysis across optimizer operators<br/>• Historical P0/P1/P2 findings and offline/race verification record |
| [🧪 VALIDATION.md](VALIDATION.md) | **Qualification Methodology, Matrices & Live SOP** | • **Methodology**: Positive/negative pair design, F/M/R/C assertion hierarchy, and `commerce-index-v1` synthetic data contracts<br/>• **Offline Matrix Results Ledger**: 72 groups / 155 scenarios (with 2026-11-25 SQ09 internal-model baseline refresh)<br/>• **Live Qualification SOP**: Isolation schema (`sgy_ixlab_*`), resource limits, timeout bounds, and 2026-11-22 live MySQL 8.0/8.4 qualification snapshot |

---

## 3. Alignment with Core Repository Documentation

Stable contracts and architectural specifications established by this initiative have been merged into the repository's core documentation:
- **Public API Specification**: [docs/api.md](../../api.md) and [docs/zh-CN/api.md](../../zh-CN/api.md) (sample cache bounds and ordered probe profile API).
- **Cost & Sampling Architecture**: [docs/zh-CN/mysql/sql_gunyu_mysql_cost_and_sampling.md](../../zh-CN/mysql/sql_gunyu_mysql_cost_and_sampling.md) (nested EXISTS ordered probe model and UTF-8 page sampling).
- **Testing Safety Specification**: [docs/testing.md](../../testing.md) (ordered probe replay contracts and regression prevention).
