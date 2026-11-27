# 08 - SQL Analysis API Performance Benchmarks

## 1. Post-Warmup Analyze Call Latency

When reusing a pre-warmed Agent on MySQL 8.0.46, the P95 latency for `Analyze` calls across three representative SQL queries was **6.76–33.57 ms** at single concurrency and **29.63–99.99 ms** at 5 concurrency. Detailed measurements for each SQL query are shown below.

| SQL Scenario | Concurrency | Successful Calls | P50 (ms) | P95 (ms) | P99 (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Single Table Equality Filter (`GC-S1-01`) | 1 | 3,558 | 2.01 | 6.76 | 14.03 |
| Single Table Equality Filter (`GC-S1-01`) | 5 | 5,861 | 5.52 | 29.63 | 42.87 |
| Uncorrelated IN Subquery (`GC-Q1-01`) | 1 | 1,812 | 4.16 | 12.29 | 20.63 |
| Uncorrelated IN Subquery (`GC-Q1-01`) | 5 | 2,662 | 11.88 | 53.09 | 73.56 |
| Three-Table JOIN (`GC-J2-01`) | 1 | 650 | 12.73 | 33.57 | 56.97 |
| Three-Table JOIN (`GC-J2-01`) | 5 | 907 | 56.39 | 99.99 | 142.30 |

Across both concurrency tiers, a total of 15,450 successful calls were completed with 0 failures. Each query was pre-warmed 100 times, followed by two consecutive rounds of 5 seconds each per concurrency tier. Quantiles were computed from the merged samples of the two rounds for each query and tier. Timing measures from entering the Go API until return, including online evidence gathering, diagnostics, and advisory optimization calculation.

Testing was based on sql-gunyu `41838e6fb0`, Go 1.25.10, and Docker Desktop Linux ARM64. The analysis process and MySQL communicated over local loopback, each limited to 1.5 CPUs, reusing synthetic data from the endurance soak test. The primary connection pool limit was 5, with no soak test probes consuming connections during this window. Sample cache reuse was observed across both tiers, with no changes in sample cache versions.

## 2. 12-Concurrency Mixed Workload Benchmark

This dataset captures mixed workload performance during an independent steady-state window on MySQL 8.0.46. Twelve concurrent callers invoked full analysis, static auditing, and execution plan endpoints in an approximate 8:1:1 ratio. The primary Agent connection pool was capped at 5; 1 connection was held by the connection lifetime probe, leaving up to 4 shared connections for requests. Over the 30-minute post-warmup window, the three entrypoints completed a combined **450.67 calls per second**.

Latencies in the table include internal API connection wait times as well as predefined error and cancellation requests.

### Latency & Throughput by Entrypoint

| User Action | Public API | Total Calls | Completed Calls/sec | P50 (ms) | P95 (ms) | P99 (ms) |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| Submit SQL for diagnostics and advisory optimization | `Analyze` | 648,965 | 360.54 | 17.18 | 100.96 | 153.34 |
| Offline SQL static audit | `AnalyzeStatic` | 81,120 | 45.07 | 0.12 | 0.31 | 0.79 |
| Retrieve native execution plan | `Explain` | 81,120 | 45.07 | 1.81 | 21.38 | 38.46 |

All three endpoints shared the same pool of callers. Throughput per row represents the actual share completed by that endpoint in the mixed workload; for instance, 45.07 calls/sec for static audits was determined by the call ratio; standalone maximum throughput capacity for static audits remains to be measured separately.

**Call Outcomes.** Among 811,205 total calls, 731,583 succeeded, 40,560 returned predefined SQL errors, 39,062 were cancelled as designed, with 0 unexpected errors. Latency spans from entry into the Go API until return, including error and cancellation paths. Existing histograms aggregate solely by endpoint and cannot isolate P95 exclusively for successful analyses. The actual execution time of business SQL inside the database also requires separate measurement.

### Test Environment & Workload Configuration

| Condition | Configuration |
| --- | --- |
| Version | sql-gunyu workspace snapshot `41838e6fb0`, Go 1.24.13, MySQL 8.0.46 |
| Resources & Network | Docker Desktop Linux ARM64, VM with 3 vCPUs, ~3.84 GiB; analysis process and MySQL each limited to 1.5 CPUs, memory capped at 1,500 MiB and 1,400 MiB respectively, communicating over local loopback |
| Data & SQL | 163 tables, 455,120 total rows. Repeated analysis of 10 fixed queries, mixed with variable-length IN lists, sorted filtering queries, rotating table access, error scenarios, and cancellations |
| Cache & Concurrency | Shared single primary Agent, connection pool cap of 5. Pre-warmed for 6 minutes, followed by 12-concurrency steady-state interval; during this interval, 1 connection was held by connection lifetime probe |
| Statistical Method | Independent rerun across 30 one-minute windows from minute 6 through minute 36. Quantiles computed after merging histograms per endpoint; throughput obtained by dividing total calls by total window seconds |

The MySQL performance benchmark for this release is `PASS`; testing completed with 0 unexpected errors. This run did not cover comparable conditions for `v0.3.1`, PostgreSQL counterpart benchmarks, API cold-start latency, or full capacity curves for individual single entrypoints.

[Return to main release report](../TEST_REPORT.md)
