# GlobalCost replay fixtures

These version-2 files are committed, sanitized L2 regression inputs. They contain MySQL
EXPLAIN references and optimizer statistics, but never DSNs, real schema names,
query results, or raw `PageSamples` rows. The MySQL 8.0.45 directory has one
fixture for every case in `../../canonical.yaml`; the test suite rejects
missing, duplicate, or stale fixture case IDs.

- `mysql-8.0.45/GC-S1-01.json` is the initial real-EXPLAIN smoke reference
  migrated from the 2026-07-19 MySQL 8.0.45 run. Its statistics are curated and
  sanitized because that historical runner did not persist the complete model
  input separately.
- `mysql-8.0.45/GC-S2-01.json`, `mysql-8.0.45/GC-S3-01.json`, and
  `mysql-8.0.45/GC-J1-02.json` were re-recorded from the disposable MySQL 8.0.45
  schema with the exact sanitized model input after the historical fixtures
  were found to lack the `created_at` range bounds required for cardinality
  replay.
- `mysql-8.0.45/GC-J1-01.json` was re-recorded from the same disposable schema
  after the historical fixture's synthetic page, buffer-pool, and index
  clustering inputs were found to underprice the two parameterized lookups.
- `mysql-8.0.45/GC-J2-01.json` was re-recorded from the same disposable schema
  after the historical fixture's synthetic composite-index cardinalities and
  clustering inputs were found to underprice the three-table lookup fanout.
- `mysql-8.0.45/GC-J3-01.json` was re-recorded from the same disposable schema
  after the historical fixture's synthetic composite-index cardinality and
  clustering inputs were found to underprice the left-join lookup fanout.
- `mysql-8.0.45/GC-Q1-01.json` was re-recorded from the same disposable schema
  after the historical fixture's synthetic range-index cardinality and
  clustering inputs were found to overprice the uncorrelated IN semijoin.
- `mysql-8.0.45/GCX-SG-01.json` was re-recorded from the same disposable schema
  after the historical fixture's synthetic range-index cardinality and
  clustering inputs were found to underprice the aggregation and ordering input.
- `mysql-8.0.45/GCX-JS-01.json` was re-recorded from the same disposable schema
  after the historical fixture's synthetic join and correlated-EXISTS index
  statistics were found to underprice the nested lookup fanout.
- `mysql-8.0.45/GCX-CTE-01.json` was re-recorded from the same disposable schema
  after the historical fixture's synthetic CTE input index statistics were found
  to overprice the materialized join and aggregation fanout.
- `mysql-8.0.45/GCX-WIN-01.json` was re-recorded from the same disposable schema
  after the historical fixture's synthetic window-join input index statistics
  were found to underprice the window TopN input and candidate-index use.
- `mysql-8.0.45/GCX-UNION-01.json` was re-recorded from the same disposable
  schema after the historical fixture's synthetic UNION-branch lookup index
  statistics were found to underprice both distinct input branches.
- `mysql-8.0.45/GCX-SG-02.json` was re-recorded from the same disposable schema
  after the historical fixture's synthetic date-range grouping index statistics
  were found to underprice the grouping and double-sort input.
- `mysql-8.0.45/GCX-SG-03.json`, `mysql-8.0.45/GCX-SG-04.json`,
  `mysql-8.0.45/GCX-JS-03.json`, `mysql-8.0.45/GCX-JS-04.json`,
  `mysql-8.0.45/GCX-CTE-03.json`, and `mysql-8.0.45/GCX-O-02.json` were
  re-recorded from the same disposable schema after their historical synthetic
  grouping, join, derived-table, and set-operation index statistics were found
  to push absolute after-cost drift beyond the reviewed tolerance.
- The other fixtures from the original 36-case workload retain the
  sanitized before/after EXPLAIN references from the same historical run and
  use a common curated statistics model. Their `source.stats_mode` records this
  limitation explicitly.
- `GCX-IM-01`, `GCX-IM-02`, `GCX-PAGE-01`, `GCX-RJ-01`, `GCX-SELF-01`, and
  `GCX-DIST-01` were recorded from a disposable MySQL 8.0.45 schema with the
  exact sanitized model input and derived candidate-index statistics.
- `GCX-DML-01`, `GCX-DML-02`, `GCX-NULL-01`, `GCX-PRED-01`, `GCX-PRED-02`,
  `GCX-RANGE-01`, `GCX-RCTE-01`, `GCX-JSON-01`, and `GCX-PART-01` were recorded
  from the same disposable MySQL version. The event cases use a dedicated
  partitioned `gc_events` table with nullable IDs, JSON data, and a stored
  generated column.
- New fixtures should be generated with `mysqlplanbench -record-fixtures` so
  the exact sanitized model input and derived candidate-index statistics are
  captured together. New captures bind `expected.database_versions` to the
  normalized exact server version. Legacy version-2 fixtures remain bound by
  `source.mysql_version` and their `mysql-<version>` directory; replay rejects
  a mismatch instead of reusing another patch or major version's expectations.

The historical curated-statistics replay records six reviewed model/MySQL
differences instead of hiding them: `GCX-Q-02`, `GCX-Q-03`, `GCX-SG-02`,
`GCX-SG-03`, and `GCX-SG-04` differ in cost direction, while `GCX-Q-03`,
`GCX-SG-03`, and `GCX-WIN-01` differ in candidate-index use. A future model
improvement changes these gates and therefore requires an explicit fixture
review. Among the six newer fixtures, `GCX-IM-02` also records an index-use
difference: MySQL intersects the `city` and `age` candidates, while the internal
model chooses only `city`. `GCX-PRED-01` records a cost-direction difference
because neither model expects the non-sargable expression to benefit from the
candidate. `GCX-RANGE-01` records both a direction and index-use difference:
MySQL uses the row-constructor ordering index, while the internal model keeps a
table scan. MySQL 8.0.45 does not expose `query_cost` for UPDATE/DELETE EXPLAIN,
so `GCX-DML-01` and `GCX-DML-02` explicitly mark native cost as unavailable and
gate access shape, candidate use, internal cost, and output cardinality instead.
Logical output cardinality remains unchanged for all 51 fixtures.

The 2026-11-02 candidate-digest revision for `GC-Q2-01` and `GCX-ANTI-01`
records the explicit outer `gc_users.PRIMARY` parameterized lookup child under
`LOOSE_SCAN`. Previously the lookup was charged by the parent and listed in its
used indexes, but absent from its children. Only `expected.after_plan_digest`
changes: costs, output rows, candidate-index use, native inputs, and tolerances
remain unchanged. `TestRecordedLooseScanRetainsOuterLookupWithoutDoubleCounting`
checks both child accesses and the parent cost as scan plus one probe per
distinct row. This is internal plan representation evidence, not a new native
capture or runtime qualification.

The `GCX-SELF-01` model expectations were recalculated offline from its
original 8.0.45 inputs. The earlier baseline had attributed both `recent`
filters to both scans. The planner now applies `previous.status = 'DONE'`
from the inner `ON` to `previous`, and keeps the two `recent` filters on
`recent`. This scan-local classification covers qualified column-to-literal
conjuncts on two directly joined physical sources. Nested join trees and
outer joins retain their own residual handling. The candidate still reverse
scans `recent` and probes `previous` by `(user_id, status)`. Its comparison
against `recent.created_at` remains a join predicate, so the probe is charged
for four examined rows. During scan-local filtering, numeric bounds on
string keys stay outside the parameterized lookup prefix. `TestRecordedSelfJoinUsesProvenOrder` checks the
scan cardinalities, ordered driver, probe key parts and work. Only the two
internal cost expectations change. The existing 8.0.45 native evidence,
plan digests, estimated output-row checks, index-use checks and tolerance are
preserved.

Run all committed fixtures without MySQL:

```bash
go run ./tests/mysql/mysqlplanbench \
  -replay-fixtures tests/mysql/workloads/fixtures/mysql-8.0.45

# Equivalent version-selecting Make target. A missing version directory fails.
make test-mysql-fixtures MYSQL_FIXTURE_VERSION=8.0.45
```

Do not mechanically rewrite fixtures after a model change. Review plan,
cardinality, index-use, direction, and MySQL error differences first.
