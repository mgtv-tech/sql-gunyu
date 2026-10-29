# GCX-JS-01 candidate-selection repair

Date: 2026-10-29

Status: targeted defect fixed and package/race checks passed; historical fixture
qualification is not fully passing. No fixture or Golden expectations were updated.

## Root cause

The offline replay already supplied the orders candidate. It was lost during
physical-plan selection, not candidate generation. The retained table-scan
alternative and the locally preferred range access priced the same downstream
Nested Loop lookup using different native-calibration row estimates:

| Component | Orders range | Orders table scan |
| --- | ---: | ---: |
| Leaf access cost | 8745.05 | 20157.10 |
| Repeated users lookup count | 42559 | 2213 |
| Users lookup work | 14895.65 | 774.55 |
| Join subtotal | 23640.70 | 20931.65 |
| Correlated logs lookup work | 28373.80 | 28373.80 |
| Candidate total | 52014.50 | 49305.45 |

The scan count came from default predicate selectivity, while the range count
used index-adjusted statistics. The artificially cheaper scan won by 5.208259%.
These figures are model costs, not observed database execution times.

Two related defects were also reproduced: an interior histogram gap returned
zero greater-than selectivity despite remaining buckets, and join planning did
not preserve a proven driver ordering through Nested Loop and FirstMatch.

## Implementation and boundaries

- `pkg/mysql/cost/join_optimizer.go`: use one reference access estimate for
  Nested Loop executions across a base relation's alternatives. Clone only the
  lookup consumer's plan, leaving native BKA, join-buffer and composite-prefix
  calibration unchanged. Preserve useful ordering in the memo frontier; decide
  dominance before compacting its backing slice.
- `pkg/mysql/cost/join_ordering.go`: prove occurrence-local driver ordering,
  remove type-compatible fixed equality prefixes, and support uniform reverse
  scans on hypothetical ascending indexes. Mixed directions, ambiguous columns,
  expressions, coercion, multi-arm predicates and unknown existing-index key
  directions retain SORT. Respect ORDER BY index-hint scope.
- `pkg/mysql/cost/subquery_optimizer.go`: propagate FirstMatch outer order and
  remove SORT only after the completed WHERE-subquery plan proves that order.
  Hash/semi joins do not inherit an ordering proof.
- `pkg/mysql/cost/selectivity.go`: use preceding cumulative bucket mass when a
  bound falls in an interior histogram gap, for both greater-than and less-than.
- `pkg/mysql/cost/plan.go`: include explicit scan direction in the plan digest.
- `pkg/mysql/cost/optimization_cache.go`: advance the access-semantics cache
  namespace to prevent reuse across the changed accounting/ordering semantics.

This is not a general migration from native-calibrated CostRows to logical
OutputRows. An intermediate broader change caused calibration and optional-index
monotonicity regressions; it was narrowed before delivery. Existing native
calibration, Golden and UNION physical-design package tests pass in the final
implementation. Candidate generation, protocol fields and real databases are
unchanged.

## Targeted result

- Selected candidates: `gc_orders.idx_gc_x_js_01_status_created_user` and
  `gc_logs.idx_gc_x_js_01_user_level_created`.
- Baseline model cost: 483993.85; candidate model cost: 52014.50.
- Candidate cost matches the recorded expectation; the original drift is gone.
- The orders driver uses a backward scan, with no redundant SORT above FirstMatch.
- Estimated output is 300 rows for both designs, rather than the erroneous 1.
  The orders logical filtered count is 25104, derived from recorded row count,
  20% status frequency and 63% remaining date-histogram mass. Native lookup
  calibration remains 42559; it is not presented as logical output cardinality.
- Candidate digest is `daf7bde3b570ecb1` rather than `1ff0351eb637b7be`,
  reflecting the explicit backward scan and removed SORT.

## Validation

Environment: Go 1.25.10, darwin/arm64, Apple M2. Commands used
`GOPROXY=off GOSUMDB=off`. All tests below are offline.

- PASS: `go test ./pkg/mysql/... ./pkg/postgresql/... -count=1`.
- PASS: `go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1`.
- PASS: `go test -race ./tests/mysql/mysqlplanbench -run '^TestCorrelatedJoinCandidateSelectionUsesConsistentRows$' -shuffle=on -count=3 -v`.
- PASS: `go vet ./pkg/mysql/cost ./tests/mysql/mysqlplanbench`.
- PASS: formatting and `git diff --check`.
- NOT PASSING: `go run ./tests/mysql/mysqlplanbench -replay-fixtures tests/mysql/workloads/fixtures/mysql-8.0.45`: 15/51 fixtures fail, versus 14/51 before this repair.

New regression coverage lives in `join_cardinality_consistency_test.go`,
`join_ordering_regression_test.go` and the planbench
`join_selection_regression_test.go`. It covers probe-count consistency with and
without statistics in both cost modes, cache/copy isolation, histogram gaps,
ordering positive and conservative negative cases, exact selected candidates,
the recorded candidate-cost tolerance, filtered rows and reversed candidate input
order. The original probe-count, histogram and ordering failures were reproduced
before their corresponding fixes.

The final historical replay retains all 14 pre-existing failing case IDs and adds
only GCX-PART-01: its histogram-gap estimate changes from 1/1 to 23043/23043 rows.
GCX-JS-01 now fails only its old digest and output-row expectations, not candidate
cost or index usage. These contract changes need explicit fixture review; the
recorded expectations were not blindly regenerated. GCX-WIN-01 passes again after
the repair was narrowed. Other pre-existing replay failures remain out of scope.

## Performance and remaining qualification

The replay benchmark runs both baseline and candidate optimization, including
fixture cloning and parsing, at 100 iterations with three serial repeats:

| Version | Time per operation | Allocated bytes per operation | Allocations per operation |
| --- | --- | --- | --- |
| Before repair | 15.17-15.77 ms | 6.01-6.07 MB | about 80088 |
| Final repair | 9.55-13.96 ms | 6.28-6.32 MB | about 88207 |

Command: `go test ./tests/mysql/mysqlplanbench -run '^$' -bench '^BenchmarkCorrelatedJoinCandidateSelection$' -benchtime=100x -count=3 -benchmem`.
The before run used a Go source overlay from the pre-repair snapshot, not a
checkout reset. Allocation count rises about 10%; bytes rise about 4-5%. Shared
host timings are noisy and do not establish a speedup or a production latency
guarantee. Interesting-order retention and defensive copies have a measurable
allocation cost.

No live MySQL/EXPLAIN ANALYZE, real-index, cross-version, production qualification,
full-repository CI or fuzz campaign was performed. No live database mutation was
authorized. Actual optimizer choice and runtime benefit remain unverified.
Golden files, fixtures, thresholds, skip rules and dependency files were not
changed by this repair. Existing dirty work was preserved; repair logs and the
pre-repair comparison snapshot are in `/tmp/sql-gunyu-js01-repair/`.
