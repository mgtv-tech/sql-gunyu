---
title: Cost-Driven Index Recommendation - Qualification & Verification
status: Implemented offline; 12/13 live comparisons pass; NOT production qualified
last_verified: 2026-10-29
---

# Cost-Driven Index Recommendation: Qualification & Verification

This document details the qualification methodology, synthetic test harnesses,
live MySQL 8.0.36 results, microbenchmarks, offline replay architecture, and open
release gates for the cost-driven index recommendation subsystem.

---

## 1. Qualification Methodology and Safety Contracts

Live database validation is opt-in and requires explicit environment authorization.
It strictly adheres to the repository's database safety requirements.

### 1.1 Strict Isolation and Infrastructure Bounds

- **Execution Preconditions**: Requires `SQL_GUNYU_PHASE3D_MUTATE=1`,
  `SQL_GUNYU_PHASE3D_VERSION=8.0.36`, and `SQL_GUNYU_PHASE3D_RUNTIME=1`.
- **Dedicated Container**: Only fresh, loopback-bound local Docker containers running
  official MySQL `8.0.36` (`arm64` image digest `mysql@sha256:a532724022429812ec797c285c1b540a644c15e248579c6bfdf12a8fbaab4964`).
- **Resource Constraints**: 2 CPU cores, 1 GiB memory limit, 128 MiB InnoDB buffer pool,
  and a 512 MiB `tmpfs` data directory (ensuring no persistent Docker data volumes exist).
- **Dedicated Schema**: Schema must be exactly `sql_gunyu_phase3d_test` and empty before execution.
- **Credential Protection**: Ephemeral credentials injected solely via environment variables;
  never stored in source files, logs, or reports.

### 1.2 Cleanup Audits

- **Per-Case Index Teardown**: Every candidate index is dropped immediately after evaluation,
  followed by an independent `information_schema.statistics` query verifying zero remaining indexes.
  An index cleanup failure halts execution immediately to avoid baseline contamination.
- **Post-Run Table Teardown**: Tables are dropped with `t.Cleanup` and verified via an
  independent query confirming zero tables remain.
- **Container Destruction**: The test runner executes `docker rm --force --volumes`, followed
  by container and volume audits verifying complete absence of test infrastructure.

### 1.3 Measurement Rigor

- **ABBA Sampling Epochs**: For runtime measurements, SELECT timings follow an
  A-B-B-A sequence (Baseline, Candidate, Candidate, Baseline) with 1 warmup and 7 recorded
  runs per epoch (14 samples total per design).
- **Semantic Checksums**: Every repetition computes a NULL-aware, order-aware result checksum
  verifying result set invariance across designs.
- **Restoration Validation**: The reverse epoch drops candidate indexes and asserts that
  the native engine returns to the baseline execution plan.
- **Write Probe**: A single 100-row UPDATE probe measures write duration on indexed columns,
  followed by immediate `ROLLBACK` and original value verification.

---

## 2. Synthetic Test Fixture

The test fixture is defined deterministically in `tests/mysql/mysqlplanbench/qualification_fixture_test.go`:

| Table | Rows | Distribution and Existing Indexes |
|---|---:|---|
| `p3d_orders` | 2,000 | `PRIMARY(id)`, `idx_user(user_id)`. `user_id = id mod 200`; `status = 1` for every 20th row (100 rows), else `0`; `amount = id mod 100`. |
| `p3d_items` | 6,000 | `PRIMARY(id)`. `sku_id = id mod 300`; `price = floor(id/7) mod 50`; `qty = (id mod 5) + 1`. |

- **Notes & Skew**: `p3d_orders.note` uses `prefix-b%` every 3rd row, `prefix-a%` otherwise;
  every 97th note is `NULL`.
- **Join Overlap**: `p3d_orders.user_id` and `p3d_items.sku_id` overlap on keys `0..199`.
  Keys `200..299` in `p3d_items` have no matching order.

---

## 3. 13-Case Live MySQL 8.0.36 Qualification Matrix

Thirteen controlled comparisons were executed on the authorized MySQL 8.0.36 container
with branch-aware index matching:

| Case | Tested Query / Design | Model Cost Before $\to$ After | SELECT Median Before $\to$ After | Write Probe Duration | Branch-Aware Gate |
|---|---|---:|---:|---:|---|
| `low_ndv_covering` | Single table equality on `status` + covering index | 202.250 $\to$ 10.275 | 0.913 ms $\to$ 0.412 ms | 2.182 ms | **PASS** |
| `high_ndv_unhelpful` | Single table full-range scan on high-NDV column | 202.250 $\to$ 202.250 | 1.516 ms $\to$ 1.206 ms | 1.608 ms | **PASS** |
| `skew_noncovering` | Skewed equality lookup, non-covering index | 202.250 $\to$ 192.150 | 1.137 ms $\to$ 1.542 ms | 1.612 ms | **PASS** |
| `skew_covering` | Skewed equality lookup, covering index | 202.250 $\to$ 191.100 | 1.246 ms $\to$ 1.142 ms | 4.193 ms | **PASS** |
| `join_branch_a` | Motivating query branch 1 + `sku_id` | 5448.000 $\to$ 5124.850 | 8.486 ms $\to$ 7.092 ms | 0.964 ms | **PASS** |
| `join_branch_b` | Motivating query branch 2 + `sku_id` | 2088.000 $\to$ 1161.000 | 2.167 ms $\to$ 4.112 ms | 1.038 ms | **PASS** |
| `union_sku` | Motivating UNION query + `sku_id` on items | 8234.800 $\to$ 5044.050 | 7.968 ms $\to$ 13.054 ms | 1.186 ms | **PASS** |
| `union_price` | Motivating UNION query + `price` on items | 8234.800 $\to$ 7735.700 | 8.053 ms $\to$ 7.766 ms | 1.009 ms | **FAIL** (open gate) |
| `union_both` | Motivating UNION query + `sku_id` & `price` | 8234.800 $\to$ 5044.050 | 7.417 ms $\to$ 13.298 ms | 1.689 ms | **PASS** |
| `union_composite` | Motivating UNION query + composite `(sku_id, price, qty)` | 8234.800 $\to$ 2381.250 | 8.038 ms $\to$ 5.697 ms | 1.613 ms | **PASS** |
| `complement_sku` | Branch-specific UNION query + `sku_id` | 1227.050 $\to$ 625.205 | 1.762 ms $\to$ 1.244 ms | 0.950 ms | **PASS** |
| `complement_price`| Branch-specific UNION query + `price` | 1227.050 $\to$ 634.728 | 1.733 ms $\to$ 1.212 ms | 1.050 ms | **PASS** |
| `complement_both` | Branch-specific UNION query + both indexes | 1227.050 $\to$ 32.883 | 1.875 ms $\to$ 0.534 ms | 1.850 ms | **PASS** |

### 3.1 Analysis of the Passing Comparisons
- **Join Order Reversal**: In `join_branch_a` and `union_sku`, adding `sku_id` on `order_items`
  reversed the join order in native MySQL: from scanning `order_items` and probing `orders(user_id)`,
  to scanning `orders` and probing `order_items(sku_id)`. The internal cost model accurately
  predicted and selected this join reversal.
- **Complementary Index Use**: In `complement_both`, MySQL and the internal model utilized
  `sku_id` in Branch 1 and `price` in Branch 2, producing a substantial cost reduction
  ($1227.050 \to 32.883$) and wall-clock improvement ($1.875 \to 0.534\text{ ms}$).

### 3.2 Detailed Analysis of the Open Gate (`union_price`)

- **Observed Discrepancy**:
  - In Branch A: Both native MySQL 8.0.36 and the internal model choose the `p3d_price` index.
  - In Branch B: Native MySQL 8.0.36 chooses table scans followed by a hash join. The internal
    model chooses a `price`-driven nested loop (modeled cost 1948.85).
- **Underlying Predicate Cardinalities**:
  - `orders` filtered rows in Branch B: actual = 335 rows; model estimate = 137 rows; native EXPLAIN estimate ≈ 24 rows.
  - `items` filtered rows in Branch B: actual = 435 rows.
- **Root Cause**: Uncalibrated cost trade-offs between hash join and parameterized nested-loop
  lookups under residual filtering. Rather than forcing optimizer hints or artificially tweaking
  cardinality constants to pass the gate, this mismatch is preserved as an open qualification defect.

---

## 4. Public Agent Pipeline Validation

End-to-end validation was conducted through the public `Agent.Analyze()` API with default
production admission thresholds on an expanded dataset (20,000 `orders` / 60,000 `items`):

| Test Query | Rows Before/After | SELECT Median Before $\to$ After | Recommended Indexes Adopted by Native Engine |
|---|---:|---:|:---:|
| `complement_both` | 1,404 / 1,404 | 12.953 ms $\to$ 1.730 ms | **Yes** (both `sku_id` and `price` used) |
| `low_ndv_covering` | 1,000 / 1,000 | 4.152 ms $\to$ 0.818 ms | **Yes** (`idx_status_covering` used) |

- **Threshold Responsiveness**: On small tables (2,000/6,000 rows), default thresholds correctly
  emit small-table rejections. Scaling to 20,000/60,000 rows activates cost-driven admission,
  generating and approving the complementary pair.

---

## 5. Offline Replay Architecture

To guarantee reproducibility without requiring a live MySQL instance on every test run,
the test suite incorporates deterministic replay infrastructure:

- **Evidence Recording**: `observations.json` stores complete engine details, baseline and
  candidate EXPLAIN plans, sampled page counts, timings, checksums, and model inputs.
- **Offline Replay Tests** (`tests/mysql/mysqlplanbench/qualification_plan_test.go`):
  Consumes recorded candidate inputs and validates that model costs, plan structures, and
  logical row counts match recorded values exactly.
- **Rejection Verification**: Replay fails if physical candidate definitions, model revisions,
  or schema identities mismatch.

---

## 6. Microbenchmarks and Concurrency Evidence

Measurements on Apple M2 (Darwin arm64, Go 1.25.10):

### 6.1 Candidate Generation Overhead (`candidate_generation_bench_test.go`)

| Workload | Generated Shapes | Latency | Memory / Allocations |
|---|---:|---:|---:|
| Single Table | 2 shapes | 8.19 – 12.12 $\mu\text{s}$ | 6.9 KB / 157 allocs |
| JOIN Occurrence | 6 shapes | 20.18 – 27.31 $\mu\text{s}$ | 15.9 KB / 344 allocs |
| Two-Branch UNION | 10 shapes | 31.62 – 32.64 $\mu\text{s}$ | 24.9 KB / 556 allocs |

### 6.2 Whole-Query Work Accounting (`whole_query_work_bench_test.go`)

| Execution Mode | Cold Latency | Warm Latency | Memory / Allocations |
|---|---:|---:|---:|
| Display Mode (Legacy) | 13.09 – 13.85 $\mu\text{s}$ | 4.56 – 5.96 $\mu\text{s}$ | 15.4 KB / 230 allocs (cold) |
| Work Mode (`whole-query-work-v3`) | 15.52 – 16.96 $\mu\text{s}$ | 5.08 – 5.19 $\mu\text{s}$ | 18.6 KB / 274 allocs (cold) |

The additional operator modeling adds ~2–3 $\mu\text{s}$ cold and ~0.2 $\mu\text{s}$ warm latency.

### 6.3 Concurrency & Race Verification

- `go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1`: Passed with zero race conditions.
- Design memos and plan caches are request-scoped and concurrently isolated.

---

## 7. Open Limitations and Release Checklist

The cost-driven index recommendation subsystem is **NOT PRODUCTION QUALIFIED** until
the following open gates are addressed:

- [ ] **Hash vs Lookup Calibration**: Reconcile Branch B in `union_price` by calibrating
  hash join setup/probe costs against parameterized nested loop lookups.
- [ ] **Multi-Version Matrix**: Validate on MySQL 8.0.32–8.0.35, 8.4 LTS, and 9.0;
  current live qualification was conducted exclusively on 8.0.36.
- [ ] **Planbench Fixture Reconciliation**: Resolve the 14 historical replay failures
  in `tests/mysql/mysqlplanbench` using reviewed, version-bound fixtures.
- [ ] **Complex Operator Scope**: Extend whole-query work accounting to HAVING clauses,
  DISTINCT aggregate states, CTE recursion, and disk temporary spill modeling.
