# 07 - MySQL Production Endurance Soak Test Report

> Return to main release report: [TEST_REPORT.md](../TEST_REPORT.md)

---

## 🎯 Executive Summary

**This MySQL endurance soak test passed all acceptance gates (PASS).**

Under simulated real-world production workload patterns, the system operated continuously under high load for **90 minutes**, processing over **2.42 million** complex SQL audit and advisory optimization analysis requests. Test results prove:

1. **Extreme Reliability**: Throughout the run, **0 Panics, 0 Timeouts, 0 Unexpected Errors**, smoothly surviving two rounds of 2.5x traffic surges with second-level self-recovery.
2. **Minimal Memory & Zero Leaks**: Steady-state heap usage remained stable at ~**63 MB**, RSS at ~**155 MB**, with a flat 90-minute curve showing zero monotonic growth; all resources fully released post-test.
3. **Zero DB Burden & Lightweight Connections**: Executed strictly safe read-only metadata and EXPLAIN probes; 455,120 rows across 163 database tables remained 100% unaltered before and after tests; database connection pool was strictly capped within **5 connections**, naturally dropping to zero during idle periods.
4. **100% Recommendation Determinism**: Across multiple sampling cycles, cache expirations, and high concurrency competition, Canary inspection cases maintained **100% determinism** in index recommendations and cost analysis with zero oscillation.

---

## 📋 Test Background & Workload Design

### 1. Test Objectives
`sql-gunyu` often operates as a foundation library for data platforms, CI/CD automated gates, or slow query governance tools. The core goals of this endurance soak test are to verify:
- Does long-running residency in memory cause leaks within the tiered metadata cache or optimizer cache?
- When facing traffic spikes, is analysis latency bounded and can throughput recover promptly?
- Do dynamic metadata sampling and connection pool rotation impose excessive load on production databases?
- Does the optimizer provide strictly deterministic recommendations under continuous computation and high concurrency?

### 2. Test Environment & Operational Conditions

| Dimension | Configuration & Parameters | Description |
| :--- | :--- | :--- |
| **Target Version** | `41838e6fb0` (Release candidate) | Go 1.24.13, Linux ARM64 |
| **Target Database** | MySQL 8.0.46 (Isolated Docker container) | Pre-populated with 163 tables and 455,120 rows of typical business data |
| **Duration** | **5,401 seconds (90 minutes)** | Covering 90 complete 1-minute metric windows |
| **Concurrency Model** | **12 baseline concurrency, 30 peak concurrency** | Including 2 traffic surge spikes + trailing silent recovery window |
| **Request Mix** | Covers the three primary public APIs: `Analyze` (full analysis), `AnalyzeStatic` (offline static analysis), and `Explain` (native execution plan) | Workload combinations include full table scans, large table JOINs, subqueries, complex aggregations, and DML audits |

```mermaid
flowchart LR
    A["Normal Steady Phase\n(12 Concurrency / ~380 QPS)"] --> B["Surge Spike I\n(30 Concurrency Peak)"]
    B --> C["Steady Recovery Phase\n(12 Concurrency Restored)"]
    C --> D["Surge Spike II\n(30 Concurrency Peak)"]
    D --> E["Long-term Steady & Rotation\n(1-Hour Connection Turnover)"]
    E --> F["Silent Reclamation Phase\n(Connections Zeroed / GC Audit)"]
```

---

## 🚀 Throughput Performance & Response Latency Analysis

Over 90 minutes, the system processed **2,425,442 requests** with an overall average throughput of **449.04 QPS**.

To evaluate whether performance degraded over extended operation, we compared steady-state performance between the early phase (minutes 6–15) and mid-to-late phase (minutes 27–36):

| Core API Entrypoint | Steady Throughput (QPS)<br>Early → Late | P50 Median Latency<br>Early → Late | P95 Response Latency<br>Early → Late | P99 Tail Latency<br>Early → Late | Degradation Evaluation |
| :--- | :---: | :---: | :---: | :---: | :---: |
| **Analyze**<br>*(Full SQL Deep Analysis)* | 377.57 → **387.53** | 16.02 ms → **15.86 ms** | 97.02 ms → **95.11 ms** | 144.45 ms → **128.19 ms** | 🟢 **Improved** (slight latency drop post-cache warmup) |
| **AnalyzeStatic**<br>*(Pure Offline AST Static Gate)* | 47.19 → **48.44** | 0.12 ms → **0.12 ms** | 0.30 ms → **0.29 ms** | 0.70 ms → **0.60 ms** | 🟢 **Stable** (ultra-fast sub-millisecond response) |
| **Explain**<br>*(Native Plan Parsing & Passthrough)* | 47.19 → **48.44** | 1.78 ms → **1.71 ms** | 27.42 ms → **25.83 ms** | 40.82 ms → **41.23 ms** | 🟢 **Stable** (bounded by network and DB execution overhead) |

### Key User Experience Takeaways
1. **Ultra-Fast & Stable Deep Analysis**: The deepest and most intensive `Analyze` pipeline returns in **under 95ms** in 95% of cases, perfectly suited for live online calls or slow query platforms.
2. **Sub-Millisecond Static Gate**: `AnalyzeStatic` requires only **0.12ms**, allowing CI/CD pipelines to scan thousands of SQL statements with negligible build time impact.
3. **Spike Resilience & Self-Healing**: After two 30-concurrency traffic spikes, all endpoints completely returned to steady state within a 1-minute window, with no connection blocking, queue backlog, or cascading timeouts.

---

## 🛡️ System Resources & Database Safety Audit

Resource telemetry during the test confirmed high friendliness to production environments:

### 1. Memory Trends & GC Performance (No Memory Leaks)
- **Flat Heap Convergence**: In steady state, active in-use heap (`HeapInuse`) consistently locked in the **62.8 ~ 62.9 MiB** range, and physical resident set size (RSS) held steady at ~**152 ~ 155 MiB**, showing no upward drift or stepped climbs.
- **Negligible GC Pauses**: Maximum single GC pause captured across the entire run was only **46.58 ms**, imperceptible to online operations.
- **Complete Post-Exit Reclamation**: After the test ended and explicit cleanup executed, heap memory returned to baseline (net increase was only 4.55 MiB, far below the 20 MiB gate threshold), and goroutines swiftly dropped from a peak of 51 to 3 (process baseline: 4), confirming zero zombie goroutines.

### 2. Database Safety & Connection Governance (Zero Production Burden)
- **Read-Only Minimal Overhead**: Strictly followed safety principles, executing only metadata reads and `EXPLAIN` without `ANALYZE`; **absolutely zero write operations**. Data and schemas across 163 tables and 455,120 rows were 100% identical before and after testing.
- **Minimal Connection Pool Footprint**: Physical MySQL connections were strictly capped within the configured limit of **5 connections**, with no extra connections spawned even during 30-concurrency surges.
- **Healthy Connection Lifecycles**:
  - **Automatic Turnover**: Connection max lifetime was configured to 1 hour; connections were safely and smoothly rotated after holding up to 3,629 seconds, with zero connection leaks.
  - **Idle Auto-Release**: During the silent observation period post-test, idle connections automatically closed down to zero, consuming zero database connection slots.
  - **Short-Lived Agent Resilience**: Edge tests executing 45 rapid constructions and teardowns of short-lived Agents proved all underlying resources were promptly released.

---

## 🔍 Advisory & Decision Determinism (Canary Inspection)

A major hazard in database advisory systems is "recommending Index A in the morning, and recommending Index B in the afternoon due to concurrency or cache jitter."

To verify decision determinism, the test suite tracked 5 representative business queries throughout the run:
- **Offline Air-Gapped Replay Validation**: Randomly captured and froze **55 execution context snapshots** containing authentic sampling data, histograms, and statistical fingerprints. Recomputed twice in a completely network-isolated container using fresh instances:
  - **Result**: **55 / 55 snapshots matched live results with 100% byte-level consistency**.
- **Cross-Cycle Recommendation Consistency**: Even though underlying statistics triggered 7 resampling passes during long-term operation, the optimizer's index designs and diagnostic findings for the 5 core queries **remained 100% identical** (e.g., for complex join `GC-J2-01`, consistently recommending `gc_users(city)` and `gc_logs(level, user_id)`).

---

## 💡 Production Deployment Recommendations

Based on the empirical data from 2.42 million calls over 90 minutes, we provide the following configuration guidelines for production deployments:

1. **Container Resource Allocations**:
   - Allocate **0.5 ~ 1 CPU core**, with a memory limit of **256 MiB ~ 512 MiB**, which easily handles hundreds of deep audit analyses per second under high concurrency.
2. **Connection Pool Configuration**:
   - A default connection pool size of `3 ~ 5` is fully adequate for high-throughput analysis without imposing connection pressure on primary or read-replica databases.
3. **Caching Policies**:
   - Retain default cache settings (`BaseTTL = 5m` for metadata, `SampleTTL = 30m` for sampling). The default lifecycles balance performance while promptly detecting schema changes.

---

## 📑 Appendix: Verification & Evidence Traceability

The endurance test was executed automatically via standardized test suites; commands and retained artifacts are available for full audit and reproduction:

- **Pre-flight Unit Test Command**:
  ```bash
  go test -tags soak ./tests/soak/mysql ./tests/soak/internal/soakkit -count=1
  ```
- **Execution Parameters**:
  ```bash
  go run -tags soak ./tests/soak/mysql \
    -duration=90m \
    -concurrency=12 \
    -sample-interval=15s \
    -fast-ttl=false \
    -out=/tmp/sql-gunyu-soak-mysql-frozen.fSAgMstG
  ```
- **Complete Evidence Archive Directory**: `/tmp/sql-gunyu-soak-mysql-frozen.fSAgMstG/`
  - `REPORT.zh-CN.md`: Automated assertion details
  - `formal/telemetry.jsonl`: Second-by-second performance and telemetry logs (including histograms for 2.42M calls)
  - `frozen-summary.json`: 55 Canary snapshots and SHA-256 validation manifest
  - `replay/formal/verdicts.json`: Air-gapped replay consistency determinations
