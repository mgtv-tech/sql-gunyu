# PostgreSQL index recommendation and cost test plan

This document defines the tests that must be written before expanding the
PostgreSQL index recommender and cost model. The structure deliberately follows
the proven MySQL test workflow while keeping every PostgreSQL parser, fixture,
metadata model, plan decoder, optimizer, cost package, and runner independent.

The test suite must protect SQL semantics first. A lower predicted cost is not
acceptable if result rows, NULL behavior, duplicate handling, preserved outer
rows, ordering, aggregation, row locking, or DML target scope changes.

## 1. MySQL testing pattern to retain

The PostgreSQL suite should retain the following testing ideas from the MySQL
implementation, not its engine code or data structures.

| MySQL pattern | PostgreSQL equivalent |
|---|---|
| Unit tests for selectivity, access paths, joins, blocking operators, guards, and cache identity | PostgreSQL-local unit tests under `pkg/postgresql/cost/internal` |
| Hand-reviewed internal plan golden manifest plus one normalized snapshot per case | PostgreSQL plan manifest and per-case snapshots under `pkg/postgresql/cost/testdata/global_cost_golden` |
| Separate public `what_if` JSON golden snapshots | PostgreSQL `analysis.WhatIfEvaluation` snapshots under `pkg/postgresql/cost/testdata/what_if_golden` |
| Versioned canonical SQL workload | `tests/postgresql/workloads/canonical.yaml` |
| Sanitized offline replay fixture for every canonical case | Version-specific fixtures under `tests/postgresql/workloads/fixtures/postgresql-<version>` |
| Real index before/after comparison against native EXPLAIN | PostgreSQL real B-tree/INCLUDE indexes and native JSON EXPLAIN in a disposable schema |
| Direction, exact candidate-index usage, output rows, checksums, cleanup, and restored baseline gates | The same gates using PostgreSQL plan nodes, relation OIDs, index OIDs/names, and result semantics |
| A reviewed subset with a 30% native-cost calibration threshold | PostgreSQL cases explicitly marked `CALIBRATED_30_PERCENT` |
| Unsupported cases remain in the workload and assert a stable reason | `NOT_EVALUABLE_*` or low-confidence cases with a required diagnostic |

The PostgreSQL runner must not import `pkg/mysql/parser`, `pkg/mysql/db`,
`pkg/mysql/explain`, `pkg/mysql/optimizer`, or `pkg/mysql/cost`. Shared test case
IDs and coverage concepts do not imply shared IR or implementation.

## 2. Test layers

Tests are split into seven layers. A case may appear in several layers, but the
canonical manifest is the source of truth for its SQL and physical designs.

1. **Shape/unit tests**: AST predicate shape, metadata normalization, candidate
   construction, renderer, formulas, numerical guards, and capability fallback.
2. **Index recommendation golden tests**: exact structured design, action,
   diagnostic, and deterministic ordering.
3. **Internal plan golden tests**: normalized before/after whole-query plan
   trees, costs, rows, physical properties, confidence, and used indexes.
4. **Public what-if contract golden tests**: provider, identity, status,
   selected suggestions, ratios, warnings, and unsupported reasons.
5. **Offline replay tests**: replay captured catalog/statistics and native plan
   evidence without PostgreSQL, sampling, current time, or map-order dependence.
6. **Real PostgreSQL tests**: create controlled data and real project-rendered
   indexes, run `ANALYZE`, compare native before/after EXPLAIN, validate result
   semantics, and prove cleanup/restoration.
7. **HypoPG tests**: repeat native candidate evaluation in one physical session
   and prove isolation, reset, provider identity, and all-or-nothing fallback.

## 3. Proposed files

```text
pkg/postgresql/optimizer/
  index_shape_test.go
  index_golden_test.go
  testdata/index_recommendation.json
  testdata/index_recommendation/*.golden.json

pkg/postgresql/cost/internal/
  access_golden_test.go
  selectivity_extended_test.go
  join_golden_test.go
  operator_golden_test.go

pkg/postgresql/cost/
  global_cost_golden_test.go
  what_if_golden_test.go
  testdata/global_cost_manifest.json
  testdata/global_cost_golden/*.golden.json
  testdata/what_if_golden/*.golden.json

tests/postgresql/
  postgresql_integration_test.go
  bulkload/
  workloads/canonical.yaml
  workloads/fixtures/postgresql-16.14/*.json
  workloads/fixtures/postgresql-17.10/*.json

internal/
  postgresqltestenv/
  postgresqltestworkload/
```

Generated local results belong under `tests/postgresql/workloads/results/` and
must remain uncommitted. Only sanitized replay fixtures are committed.

## 4. Canonical manifest contract

Each canonical case should declare stable SQL, required tables, candidate
designs, semantic gates, and its calibration class. Literal predicate values
may affect the current-query benefit estimate but must not change the default
persistent candidate design.

```yaml
version: 1
cases:
  - id: PG-S3-01
    title: Equality plus range and covering projection
    tags: [select, filter, range, index, include]
    profiles: [postgresql/16/v1, postgresql/17/v1]
    sql: >-
      SELECT id, amount FROM pg_orders
      WHERE tenant_id = 42 AND created_at >= DATE '2026-01-01'
    tables: [pg_orders]
    candidate_indexes:
      - table: pg_orders
        name: idx_pg_s3_01_tenant_created
        method: btree
        keys:
          - {column: tenant_id, direction: ASC, nulls: LAST}
          - {column: created_at, direction: ASC, nulls: LAST}
        include: [id, amount]
    expected:
      recommendation: ACTION
      cost_class: CALIBRATED_30_PERCENT
      output_rows_equal: true
      native_candidate_index_required: true
```

Manifest validation must reject duplicate IDs, unknown profiles or cost
classes, empty SQL, invalid identifiers, duplicate key columns, INCLUDE/key
overlap, undeclared tables, and calibrated cases without semantic gates.

### 4.1 PostgreSQL-specific SQL syntax matrix

The canonical workload also contains `PG-SYNTAX-01` through
`PG-SYNTAX-45`. These cases are not substitutes for the cost families below;
they ensure the PostgreSQL-owned parser, query-block walker, and binder accept
and retain engine-specific syntax used by real applications:

- JSONB containment/extraction and SQL JSONPath predicates;
- arrays (`ANY`, overlap, and slices) and range containment;
- `ILIKE`, regular expressions, `IS DISTINCT FROM`, and row constructors;
- aggregate `FILTER`, aggregate-local `ORDER BY`, and `GROUPING SETS`;
- named windows, explicit frames and frame exclusion;
- `FETCH FIRST ... WITH TIES`, `LATERAL`, `WITH ORDINALITY`, and
  `TABLESAMPLE ... REPEATABLE`;
- recursive `SEARCH`/`CYCLE`, data-modifying CTEs, `RETURNING`, identity
  `OVERRIDING`, and `MERGE`;
- PostgreSQL locking variants, `ONLY`, `VALUES` range subqueries,
  `generate_series`, explicit collations, and `AT TIME ZONE`;
- both `INTERSECT` and `EXCEPT`, `SIMILAR TO`, full-text search, and
  network-address containment;
- geometric operators, XML expressions, ordered-set aggregates, `ROLLUP`,
  `OVERLAPS`, `BETWEEN SYMMETRIC`, and `IS UNKNOWN`;
- `ROWS FROM`, `TABLE`, `DEFAULT VALUES`, `ON CONFLICT DO NOTHING`,
  `DELETE ... USING ... RETURNING`, `MERGE ... DO NOTHING`, and `LIMIT ALL`.

Every syntax case must parse under both declared profiles, pass the project
parser and binder, retain the expected PostgreSQL native AST node types and
public feature flags, and participate in the exact replay case/profile product.
Unsupported optimization semantics remain diagnostic; successful parsing must
not be converted into an unsafe index or rewrite recommendation.

The opt-in real-database suite also plans every syntax case with native
`EXPLAIN (FORMAT JSON)` on the explicitly selected major. It creates only
type-correct fixture tables inside one uncommitted disposable-schema
transaction; DML is never run with `ANALYZE`, the transaction is rolled back,
and absence of the schema is asserted afterward.

## 5. Index recommendation matrix

### 5.1 Predicate, ordering, and coverage

| ID | SQL/index shape | Required assertion |
|---|---|---|
| PG-IDX-S1-01 | High-selectivity equality | One B-tree key; executable action |
| PG-IDX-S1-02 | Low-selectivity equality | No action or baseline-best result based on stable NDV, not the current literal |
| PG-IDX-S2-01 | Single range predicate | Range column is the final search key |
| PG-IDX-S3-01 | Equality plus range | Equality keys precede the range key |
| PG-IDX-S3-02 | Multiple equality columns with different NDV | Documented stable ordering policy; no literal-dependent reordering |
| PG-IDX-S4-01 | Covering projection | Non-key projected columns use INCLUDE |
| PG-IDX-S4-02 | Projection repeats a key | Key is not duplicated in INCLUDE |
| PG-IDX-S5-01 | Equality plus `ORDER BY ... DESC NULLS FIRST` | Direction and NULL ordering are preserved exactly |
| PG-IDX-S5-02 | Mixed ASC/DESC ordering | Full ordered key sequence is preserved or explicitly degraded |
| PG-IDX-S5-03 | ORDER BY expression/collation | No executable action without expression, collation, and operator-class proof |
| PG-IDX-S6-01 | ORDER BY with LIMIT | Candidate can eliminate the supported sort shape |
| PG-IDX-S6-02 | Large OFFSET | Index design remains correct; recommendation does not claim OFFSET work disappears |

### 5.2 Existing-index suppression and redundancy

| ID | Existing design | Required assertion |
|---|---|---|
| PG-IDX-E1-01 | Exact B-tree keys and INCLUDE | Candidate suppressed |
| PG-IDX-E1-02 | Longer B-tree with candidate as prefix and full coverage | Candidate suppressed |
| PG-IDX-E1-03 | Shorter prefix | Full candidate retained |
| PG-IDX-E1-04 | Same columns, wrong order | Candidate retained or qualified; never treated as equivalent |
| PG-IDX-E1-05 | Same columns, incompatible direction/NULL ordering | Ordering candidate not suppressed |
| PG-IDX-E1-06 | Invalid or not-ready index | Candidate not suppressed |
| PG-IDX-E1-07 | Existing partial index | Does not suppress a general candidate unless implication is proven |
| PG-IDX-E1-08 | Existing expression index | Does not suppress a plain-column candidate |
| PG-IDX-E1-09 | Same columns using GIN/GiST/SP-GiST/BRIN/Hash | Does not suppress a B-tree candidate |
| PG-IDX-E1-10 | Duplicate candidates from multiple predicates/rules | One stable candidate and one suggestion ID |

### 5.3 JOIN, query blocks, and ownership

| ID | Shape | Required assertion |
|---|---|---|
| PG-IDX-J1-01 | Two-table lookup join | Candidate attaches to the correct inner relation OID |
| PG-IDX-J1-02 | Join equality plus inner filter | Composite order reflects lookup equality and filter shape |
| PG-IDX-J1-03 | Three-table join with repeated column names | No cross-table column leakage |
| PG-IDX-J1-04 | LEFT/RIGHT/FULL JOIN | Preserved-side semantics do not cause unsafe predicate pushdown or index action |
| PG-IDX-J1-05 | LATERAL/correlated subquery | Correlation ownership is retained; parameterized lookup key is relation-correct |
| PG-IDX-Q1-01 | Uncorrelated IN | Candidate belongs to the subquery relation |
| PG-IDX-Q2-01 | Correlated EXISTS | Candidate uses correlation keys before inner filters when supported |
| PG-IDX-Q3-01 | Nullable NOT IN | No rewrite suggestion that changes NULL semantics |
| PG-IDX-C1-01 | CTE referenced twice | One physical-table design, not duplicate CTE-local indexes |
| PG-IDX-U1-01 | UNION branches share the same table/design | Candidate deduplicated across query blocks |
| PG-IDX-DIST-01 | DISTINCT ON plus ORDER BY | Candidate ordering respects the DISTINCT ON prefix and does not change the selected row |
| PG-IDX-DML-01 | UPDATE FROM/DELETE USING | Candidate ownership follows the target/source relation; no rewrite action changes multi-match behavior |
| PG-IDX-DML-02 | INSERT ON CONFLICT | Conflict-target index is recognized; no duplicate or semantically different unique index is proposed |
| PG-IDX-DML-03 | SELECT/UPDATE FOR UPDATE | Recommendation preserves row-locking scope and emits no rewrite that removes the locking clause |

### 5.4 PostgreSQL-specific safety and renderer cases

| ID | Shape | Required assertion |
|---|---|---|
| PG-IDX-P1-01 | Unproven partial predicate | Diagnostic only; no SQL action |
| PG-IDX-P1-02 | Proven stable predicate but no structured implication proof | Still no action |
| PG-IDX-X1-01 | Non-immutable expression | Diagnostic only |
| PG-IDX-X1-02 | Immutable expression but unknown operator class/collation | Diagnostic only |
| PG-IDX-A1-01 | GIN/GiST/SP-GiST/BRIN/Hash requested | Recognized capability degradation for every method |
| PG-IDX-T1-01 | Wide/unsupported key type | Reject or reduce to INCLUDE with a reason |
| PG-IDX-T1-02 | Excessive key/INCLUDE width | No executable action when PostgreSQL limits cannot be established safely |
| PG-IDX-PART-01 | Partitioned table and partition-local indexes | Candidate targets the correct partitioned relation and never invents an unsupported global index |
| PG-IDX-R1-01 | Reserved words, dots, embedded quotes, mixed case, UTF-8 | Exact PostgreSQL quoting and executable parse |
| PG-IDX-R1-02 | Generated name exceeds 63 bytes | Deterministic UTF-8-safe truncation plus collision-resistant suffix |
| PG-IDX-R1-03 | Empty/unknown identifiers or access method | Renderer returns an error and no SQL |
| PG-IDX-STABLE-01 | Reversed metadata/candidate/map order | Byte-identical structured output |
| PG-IDX-STABLE-02 | Different bound literal values, same fingerprint | Identical persistent index design |

Every safe-action case must parse the rendered DDL with `pg_query_go`. Selected
cases must also execute the exact renderer output in real PostgreSQL and verify
the created index definition through `pg_index`, `pg_class`, `pg_attribute`,
and `pg_get_indexdef`.

## 6. Cost-model canonical matrix

The case families intentionally mirror the MySQL canonical workload so that
coverage can be compared by query shape, while SQL and expectations remain
PostgreSQL-specific.

The classes in the tables below are target classes. Until reviewed replay
evidence passes for both PostgreSQL 16 and 17, cases targeting
`CALIBRATED_30_PERCENT` remain `DIRECTION_AND_SHAPE` in the canonical manifest.
An offline contract test rejects any premature calibration claim.

### 6.1 Single-relation access and selectivity

| ID | Case | Initial class |
|---|---|---|
| PG-S1-01 | High-selectivity equality | CALIBRATED_30_PERCENT |
| PG-S1-02 | Low-selectivity equality; baseline remains best | CALIBRATED_30_PERCENT |
| PG-S1-03 | MCV hot value versus non-MCV value | CALIBRATED_30_PERCENT |
| PG-S1-04 | NULL fraction with `IS NULL`/`IS NOT NULL` | CALIBRATED_30_PERCENT |
| PG-S2-01 | Numeric/date range inside histogram | CALIBRATED_30_PERCENT |
| PG-S2-02 | Range below minimum and above maximum | CALIBRATED_30_PERCENT |
| PG-S3-01 | Equality plus range composite B-tree | CALIBRATED_30_PERCENT |
| PG-S3-02 | Multi-column extended-statistics dependency | CALIBRATED_30_PERCENT when statistics are available; otherwise NOT_EVALUABLE_STATS |
| PG-S4-01 | Index Scan with heap fetches | CALIBRATED_30_PERCENT |
| PG-S4-02 | Index Only Scan after `VACUUM (ANALYZE)` | CALIBRATED_30_PERCENT |
| PG-S4-03 | Partial visibility map | DIRECTION_AND_SHAPE |
| PG-S5-01 | Filter plus ORDER BY/LIMIT using index order | CALIBRATED_30_PERCENT |
| PG-S5-02 | Incremental Sort with presorted prefix | DIRECTION_AND_SHAPE until group estimation is calibrated |
| PG-S6-01 | Large OFFSET | DIRECTION_AND_SHAPE |
| PG-S7-01 | Bitmap AND/intersection | CALIBRATED_30_PERCENT |
| PG-S7-02 | Bitmap OR/union | CALIBRATED_30_PERCENT |
| PG-S7-03 | Lossy bitmap caused by constrained work_mem | NOT_EVALUABLE_OPERATOR or LOW confidence with reason |
| PG-S8-01 | Non-sargable cast/collation/operator mismatch | DIRECTION_AND_SHAPE or explicit degradation |

### 6.2 JOINs

| ID | Case | Initial class |
|---|---|---|
| PG-J1-01 | Two-table parameterized lookup/Nested Loop | CALIBRATED_30_PERCENT |
| PG-J1-02 | Join lookup plus composite inner filter | CALIBRATED_30_PERCENT |
| PG-J2-01 | Three-table join reorder around selective driver | DIRECTION_AND_SHAPE |
| PG-J3-01 | Hash Join over two scans | CALIBRATED_30_PERCENT |
| PG-J3-02 | Merge Join with ordered inputs | CALIBRATED_30_PERCENT |
| PG-J3-03 | Nested Loop versus Hash Join crossover | DIRECTION_AND_SHAPE |
| PG-J4-01 | LEFT JOIN preserved rows | DIRECTION_AND_SHAPE plus exact output rows/checksum |
| PG-J4-02 | RIGHT JOIN preserved rows | DIRECTION_AND_SHAPE plus exact output rows/checksum |
| PG-J4-03 | FULL JOIN | DIRECTION_AND_SHAPE plus exact output rows/checksum |
| PG-J5-01 | Non-equi join | LOW confidence or NOT_EVALUABLE_OPERATOR with reason |
| PG-J6-01 | Memoize under parameterized Nested Loop | DIRECTION_AND_SHAPE |

### 6.3 Subqueries, CTEs, sets, aggregation, and windows

| ID | Case | Initial class |
|---|---|---|
| PG-Q1-01 | Uncorrelated IN/semi join | DIRECTION_AND_SHAPE |
| PG-Q2-01 | Correlated EXISTS | DIRECTION_AND_SHAPE |
| PG-Q2-02 | Correlated scalar aggregate subquery | DIRECTION_AND_SHAPE |
| PG-Q3-01 | Nullable NOT IN | Semantic checksum gate; NOT_EVALUABLE if null-aware path is not modeled |
| PG-Q3-02 | NOT EXISTS/anti join | DIRECTION_AND_SHAPE |
| PG-C1-01 | Inlined single-use CTE | DIRECTION_AND_SHAPE |
| PG-C1-02 | `MATERIALIZED` shared CTE | DIRECTION_AND_SHAPE |
| PG-C1-03 | `NOT MATERIALIZED` CTE | DIRECTION_AND_SHAPE |
| PG-C2-01 | Recursive CTE with bounded growth | LOW confidence or NOT_EVALUABLE_OPERATOR |
| PG-O1-01 | UNION ALL | DIRECTION_AND_SHAPE |
| PG-O1-02 | UNION DISTINCT blocking dedup | DIRECTION_AND_SHAPE |
| PG-O1-03 | INTERSECT/EXCEPT | DIRECTION_AND_SHAPE |
| PG-A1-01 | Plain Aggregate | CALIBRATED_30_PERCENT |
| PG-A1-02 | GroupAggregate with Sort | CALIBRATED_30_PERCENT |
| PG-A1-03 | HashAggregate in work_mem | CALIBRATED_30_PERCENT |
| PG-A1-04 | HashAggregate spill risk | LOW confidence with explicit reason |
| PG-W1-01 | WindowAgg reuses candidate ordering | DIRECTION_AND_SHAPE |
| PG-W1-02 | WindowAgg requires sort | DIRECTION_AND_SHAPE |
| PG-W1-03 | Top-N over window result | DIRECTION_AND_SHAPE |
| PG-DIST-01 | DISTINCT ON with deterministic ordering | DIRECTION_AND_SHAPE plus exact ordered checksum |

### 6.4 Parallel, partition, DML, and unsupported paths

| ID | Case | Initial class |
|---|---|---|
| PG-PAR-01 | Parallel Seq Scan + Gather | CALIBRATED_30_PERCENT after worker divisor validation |
| PG-PAR-02 | Gather Merge | DIRECTION_AND_SHAPE |
| PG-PART-01 | RANGE partition pruning | CALIBRATED_30_PERCENT |
| PG-PART-02 | Runtime/parameterized pruning | LOW confidence or NOT_EVALUABLE_OPERATOR |
| PG-PART-03 | Append/Merge Append across selected partitions | DIRECTION_AND_SHAPE |
| PG-DML-01 | Bounded UPDATE lookup plus index maintenance | DIRECTION_AND_SHAPE |
| PG-DML-02 | Bounded DELETE lookup plus index maintenance | DIRECTION_AND_SHAPE |
| PG-DML-03 | INSERT ... SELECT target write amplification | DIRECTION_AND_SHAPE |
| PG-DML-04 | Candidate index adds write cost | Required cost increase on the write component |
| PG-DML-05 | UPDATE FROM with multiple matching source rows | Semantic gate and LOW confidence/NOT_EVALUABLE when write cardinality is ambiguous |
| PG-DML-06 | DELETE USING | Target row cardinality and locking scope remain explicit |
| PG-DML-07 | INSERT ON CONFLICT DO UPDATE | Conflict lookup and target write cost remain separate |
| PG-LOCK-01 | SELECT FOR UPDATE/SHARE | LockRows node retained; no runtime lock-wait estimate is claimed |
| PG-X-01 | Foreign Scan/FDW | NOT_EVALUABLE_OPERATOR |
| PG-X-02 | Custom Scan/extension access method | NOT_EVALUABLE_OPERATOR |
| PG-X-03 | Missing relation statistics | NOT_EVALUABLE_STATS |
| PG-X-04 | NaN/Inf/overflow/negative rows or cost | NOT_EVALUABLE_OVERFLOW and finite zero-valued public estimates |
| PG-X-05 | Planning identity mismatch | No comparison and stable diagnostic |

## 7. Golden assertions

### 7.1 Internal plan snapshot

Each whole-query golden snapshot must contain normalized, stable fields:

- profile and model revision;
- normalized plan digest;
- node path and operator;
- startup, run, and total cost;
- output rows, cost rows, and row width;
- relation OID identity and used index identity;
- ordering, parameterization, parallel, partition, and materialization properties;
- confidence and structured unsupported/warning codes;
- children in semantic plan order.

Human-readable localized descriptions and raw map iteration order are excluded.
Floating-point fields use one documented rounding rule.

Every case is planned twice: canonical input order and reversed
relation/candidate/statistics input order. The normalized snapshots must be
byte-identical before comparison with committed golden files. Missing or stale
golden files fail the suite.

Semantic assertions run before snapshot comparison:

- the plan is finite and structurally valid;
- before/after logical output rows are equal;
- expected operators exist and forbidden operators do not;
- exact candidate index identities match;
- cost relation is explicitly `less`, `equal`, or `greater`;
- blocking and preserved-row operators remain present where required;
- local access-path costs are never compared with WHOLE_QUERY costs.

### 7.2 Public what-if snapshots

Keep public snapshots separate from internal plan snapshots. Required cases:

- evaluated and improved;
- evaluated but baseline best;
- no candidate;
- unsafe candidate;
- missing statistics;
- unsupported SQL/operator;
- planning identity mismatch;
- HypoPG preferred fallback;
- HypoPG required failure;
- native HypoPG success without internal-cost mixing.

### 7.3 PG17 physical-index replay golden

The PG17 physical-index Golden must be completely offline. Its input file,
`tests/postgresql/workloads/fixtures/postgresql-17.10/canonical_pg17_physical_replay.input.json`,
contains the normalized native before/after plan trees, consumed planner
settings, sanitized base relation/column statistics, and the index-metadata
deltas for each physical candidate. Live relation, namespace, type, collation,
and index OIDs are removed or mapped to deterministic fixture identities, and
catalog maintenance timestamps are cleared.

The offline test reconstructs the metadata snapshot for every plan, reruns the
internal model for all 112 baselines and 53 post-index plans, and compares the
recomputed cost, relative error, evaluability status, and normalized plan
strings with
the adjacent `canonical_pg17_physical_replay.golden.json`.
It must not open a database, read a DSN, or silently reuse the expected model
cost as input.

The connected PG17.10 matrix is a separate capture/freshness test. It creates
real indexes, captures normalized replay inputs, and compares both input and
output with the committed files. An intentional change may update both files
only with `SQL_GUNYU_UPDATE_POSTGRES_GOLDEN=1`; connected and fully offline
tests must then be rerun without the flag. PostgreSQL image, planner,
statistics, or model drift must be reviewed semantically before acceptance.

## 8. Offline replay fixture

Following the MySQL replay boundary, each supported PostgreSQL profile gets a
reviewed, versioned capture containing every canonical case. PostgreSQL keeps
the shared catalog/settings input separate from the expected comparison output
so common evidence is not duplicated for every case. A capture contains:

- format version and canonical case definition;
- PostgreSQL major/patch and profile;
- consumed planner settings with units;
- sanitized relation/index/column/extended-statistics snapshots;
- normalized native before/after plan summaries and estimated total costs;
- project before/after plan summaries and costs;
- candidate design fingerprint and exact rendered DDL;
- native/project used candidate indexes;
- direction, output-row, checksum, calibration, cleanup, and restoration gates;
- confidence and structured unsupported reasons.

Fixtures must not contain DSNs, passwords, hostnames, role names, production
database/schema names, raw sampled values, query results, current timestamps,
or nondeterministically ordered maps. Generic canonical SQL literals and
controlled fixture distributions are allowed.

Replay tests must prove:

1. captured case and candidate counts exactly match the canonical manifest;
2. fixture SQL, table list, and candidate fingerprint match the manifest;
3. replay requires no database or sampling;
4. serialized statistics, rather than current defaults, drive the result;
5. repeated replay is byte-identical;
6. every calibrated case passes its before and after thresholds.

## 9. Real PostgreSQL capture workflow

The PostgreSQL connected matrix mirrors the MySQL planbench safety lifecycle,
adapted to PostgreSQL transactional and catalog behavior. Its implementation
stays with the package whose unexported model it exercises instead of adding a
second generic runner abstraction.

1. Verify the DSN targets PostgreSQL 16/17 and an explicitly disposable schema.
2. Reject remote DDL unless separately and explicitly authorized.
3. Drop only the exact `idx_pg_*` and `sql_gunyu_*` objects declared by the
   runner, then assert a clean baseline.
4. Create deterministic tables/data with `generate_series`; never use random
   sampling order or user data.
5. Run `ANALYZE`; run `VACUUM (ANALYZE)` only in visibility-map cases.
6. Capture server version, consumed planner GUCs, catalog/statistics snapshot,
   and native baseline JSON EXPLAIN.
7. Run the project pipeline and verify its recommended design matches the
   canonical fingerprint.
8. Execute the exact renderer-produced index DDL, run `ANALYZE`, and capture
   native candidate EXPLAIN.
9. Evaluate the project baseline and candidate with one complete provider and
   model identity.
10. For controlled SELECT cases, execute before/after queries after warmups and
    compare row count and a NULL-aware result checksum. Explicit outer ORDER BY
    makes the checksum order-sensitive; otherwise rows are canonicalized.
11. Actual runtime is reported but is never a model-accuracy gate.
12. Drop candidate indexes/schema, rerun `ANALYZE` where applicable, and verify
    baseline plan shape, used indexes, and cost restoration within a documented
    tolerance.
13. Record a sanitized fixture only through an explicit flag and explicit output
    directory.

DML cases operate only on controlled test tables. They run in a transaction
that is rolled back or use EXPLAIN without ANALYZE; normal library analysis must
still never execute submitted DML or DDL.

Cleanup must be registered before mutation, use its own bounded context, report
DROP/rollback/close errors, and be followed by a catalog assertion that no
candidate index, disposable schema, or HypoPG object remains.

## 10. Cost calibration policy

Each case declares exactly one class:

- `CALIBRATED_30_PERCENT`: project and native PostgreSQL estimated total cost
  are compared separately for baseline and candidate. Relative error
  `abs(project-native)/native` must be at most 30% for both.
- `DIRECTION_AND_SHAPE`: numeric equivalence is not claimed, but cost direction,
  plan structure, output rows, and index/operator use must agree.
- `LOW_CONFIDENCE`: evaluation is permitted only with a stable reason describing
  the omitted dependency.
- `NOT_EVALUABLE_STATS`, `NOT_EVALUABLE_OPERATOR`, or
  `NOT_EVALUABLE_OVERFLOW`: no candidate ranking or improvement claim is allowed.

A case may move to `CALIBRATED_30_PERCENT` only after both PostgreSQL 16 and 17
fixtures or real evidence pass. A threshold failure must fix the general model
or downgrade the declared class with an explicit missing dependency. It must
never add a SQL-literal or case-ID special case.

Besides numeric error, every real calibrated case requires:

- the native and project cost directions agree;
- the native plan uses the exact expected candidate index when required;
- logical output rows and result checksums are unchanged;
- candidate design is invariant across at least two bound literal values;
- cleanup succeeds and the baseline is restored.

## 11. Provider matrices

### 11.1 Internal provider without HypoPG

The default connected mode must be tested independently from the HypoPG
provider:

- default and explicit `HypoPGDisabled` modes never initialize or call a
  HypoPG provider;
- public provider and model identities are
  `SQL_GUNYU_POSTGRESQL_INTERNAL`, with `INTERNAL_COST_UNIT`;
- baseline and at least one candidate are evaluated through the complete
  connected Agent pipeline;
- disabled mode does not emit a provider-fallback warning;
- a preferred-mode missing-extension failure discards its partial state and
  recomputes one complete internal evaluation;
- model/native direction and the controlled 30% access-path threshold pass;
- analysis creates no physical or hypothetical index and the final residue
  audit is empty.

Run this matrix with `make test-postgresql-no-hypopg`.

The broader PG17 physical-index comparison runs with
`make test-postgresql-canonical-real-index`. It must schedule all 112 canonical
SQL statements, capture 112 native baselines, and physically create and remove
all 53 declared candidates one at a time. Lifecycle success and cost-model
agreement are separate results: the test fails on incomplete capture, unsafe
execution, provider mixing, index lifecycle errors, or residue, while its
sanitized report records direction and numeric mismatches without hiding them
behind a passing command.

### 11.2 HypoPG provider

HypoPG keeps a separate native-cost suite and never participates in internal
30% calibration.

- disabled mode never probes;
- preferred probe failure performs a fresh all-internal evaluation;
- required probe failure returns a provider error;
- baseline, each single candidate, and bounded combinations use one physical
  connection and one planning context;
- unsupported candidates are skipped without internal mixing;
- hypothetical indexes are visible only in the creating session;
- reset succeeds after every candidate set;
- reset/rollback failure discards the connection and all native partial results;
- extension functions are schema-qualified and verified as extension-owned;
- renderer DDL is passed as a bound function argument;
- post-test catalog and `hypopg_list_indexes` checks find no residual state.

## 12. Performance, cache, and concurrency gates

Like the MySQL cost suite, PostgreSQL tests must cover the behavior around the
model rather than only formula outputs.

- candidate enumeration and combination counts are bounded and stable;
- reversing relation, index, statistics, and candidate input order yields the
  same fingerprints, rankings, and snapshots;
- metadata/cache keys separate profile, database, role, search path, RLS,
  planner settings, and catalog/statistics snapshots;
- cache values are copied before what-if mutation and remain race-safe;
- cache invalidation follows DDL and fixture setup changes;
- repeated AST traversal, EXPLAIN calls, catalog round trips, and candidate
  recomputation are counted in focused tests;
- benchmarks cover a single relation, a three-way join, shared CTE, window
  ordering, and the maximum supported candidate set;
- a reviewed performance regression above 5% in time or allocations requires
  explanation, but never justifies a semantic shortcut;
- `go test -race` covers PostgreSQL metadata caches, catalogs, provider
  selection, and concurrent Agent requests.

## 13. Implementation order

Tests should be added in this order and are expected to fail before the related
implementation is expanded:

1. Canonical manifest schema and validation tests.
2. Index recommendation manifest/golden tests, beginning with existing-index
   direction/NULL-ordering mismatches and query-block ownership.
3. Positive Bitmap, Index Only visibility, and access-path golden tests.
4. JOIN and blocking-operator unit/golden tests.
5. Whole-query plan and public what-if golden infrastructure.
6. PostgreSQL-local offline replay fixture schema and deterministic replay.
7. PostgreSQL 17 connected capture and fixtures.
8. PostgreSQL 16 fixed-image fixtures.
9. HypoPG real-session fixtures and isolation tests.
10. Only after reviewing failures, implement model/recommender changes one case
    family at a time.

The first implementation milestone should contain tests and fixture contracts,
not changes to cost constants. Golden files are updated only after the semantic
assertions pass and the algorithmic difference is reviewed.

## 14. Planned commands

```bash
go test ./pkg/postgresql/optimizer/... -count=1
go test ./pkg/postgresql/cost/internal/... -count=1
go test ./pkg/postgresql/cost/... -count=1
go test ./internal/postgresqltestenv ./internal/postgresqltestworkload ./tests/postgresql/bulkload -count=1
go test ./pkg/postgresql/... -count=1
go test ./... -count=1
go vet ./...
go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1
git diff --check
```

Real PostgreSQL and HypoPG runs remain opt-in through
`SQL_GUNYU_POSTGRES_TEST_DSN`. PostgreSQL 16 and 17 must run as separate fixed
image jobs so a result from one major cannot stand in for the other.

The current connected execution scope is PostgreSQL 17 only. PostgreSQL 17.10
passed the 45-statement native syntax matrix, real access-path and whole-query
calibration checks, HypoPG session/isolation/cleanup checks, and the final
managed-object residue audit. PostgreSQL 16 was intentionally not executed;
therefore the dual-profile replay fixture and calibration gates remain open.
