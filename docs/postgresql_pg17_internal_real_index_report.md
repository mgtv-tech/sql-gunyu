# PostgreSQL 17 physical-index replay summary

This archived PostgreSQL 17.10 run covers all 112 statements in
`tests/postgresql/workloads/canonical.yaml` with historical model revision
`pg-cost-v2`; its costs must not be compared directly with the current `pg-cost-v4`.
The current Chinese per-case replay report is in
[`postgresql_pg17_canonical_test_report_zh.md`](postgresql_pg17_canonical_test_report_zh.md),
and the archived `pg-cost-v2` machine-readable plan/cost evidence is in
[`postgresql_pg17_internal_real_index_report.json`](postgresql_pg17_internal_real_index_report.json).

## Corrected test flow

For every case, PostgreSQL first produces a baseline JSON EXPLAIN plan and
cost. The internal model receives that exact plan, the matching planner
settings, and the same catalog/statistics snapshot.

For every declared candidate, the test then:

1. physically creates only that index and verifies it in `pg_catalog`;
2. asks PostgreSQL for a new JSON EXPLAIN plan and cost;
3. recollects table and real-index metadata while the index still exists;
4. has the internal model replay the new PostgreSQL plan using those physical
   statistics;
5. compares cost and the complete operator/relation/index/order tree; and
6. drops the index and verifies cleanup before testing the next candidate.

The pre-DDL recommendation what-if remains available as separate JSON evidence
under `pre_ddl_what_if_model`; it is not used as the post-index internal cost.

The exact Golden is fully offline. The committed
`tests/postgresql/workloads/fixtures/postgresql-17.10/canonical_pg17_physical_replay.input.json`
contains normalized before/after
plans, settings, sanitized metadata/statistics, and candidate index deltas. The
offline test reruns all internal estimates and compares them with
the adjacent `canonical_pg17_physical_replay.golden.json` without opening a database or
reading a DSN. The connected matrix only captures and checks fixture freshness.
Updates require `SQL_GUNYU_UPDATE_POSTGRES_GOLDEN=1`, followed by connected and
offline runs without the flag after reviewing the semantic diff.

## Results

| Metric | Result |
|---|---:|
| PostgreSQL baseline plans | 112 / 112 |
| Evaluable internal baseline replays | 102 / 112 |
| Evaluable baselines within 30% | 102 / 102 |
| Matching baseline replay plan trees | 109 / 112 |
| Physical indexes created and removed | 53 / 53 |
| Evaluable post-index physical replays | 51 / 53 |
| Post-index physical replays within 30% | 49 / 51 |
| Matching post-index replay plan trees | 51 / 53 |
| PostgreSQL plans using the candidate | 37 / 53 |
| Managed schema/index residue | 0 |

The two post-index numeric exceptions are retained in the per-case table; the
two non-evaluable post-index cases are `PG-PART-01` and `PG-PART-03`. Plan-tree
mismatches are listed with both PostgreSQL and internal trees in the Chinese
report.

“Plan match” means that the internal costing layer structurally replayed the
PostgreSQL plan. It does not mean that sql-gunyu independently searched the
PostgreSQL plan space and selected the same plan.

## Scope

The run uses EXPLAIN without ANALYZE. It does not execute workload DML, measure
runtime, initialize HypoPG, or test PostgreSQL 16. Costs are planning units and
must not be interpreted as execution time.
