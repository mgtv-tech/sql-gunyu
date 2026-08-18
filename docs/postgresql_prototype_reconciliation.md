# PostgreSQL prototype reconciliation

## Scope

The legacy PostgreSQL prototype is preserved by merge parent
`1a9389dbb725ac2180c182164716f5eea52ef8dd`. It was developed from the shared
base `f372ec1a0315db7779724cf5974e6b47d6b7a987` under `pkg/postgres` and added
shared implementation layers under `pkg/internal/core` and
`pkg/internal/domain/sql`.

The active implementation remains the independent `pkg/postgresql` pipeline
and the public contracts in `pkg/analysis`. The legacy implementation files
are intentionally not copied into the active tree because keeping both
pipelines would create duplicate public APIs, rule registries, metadata models,
and PostgreSQL dependency ownership.

The merge records ancestry and keeps the complete prototype recoverable. It is
not evidence that every legacy diagnostic has been reimplemented.

## Covered capabilities

The active implementation already covers the main legacy entry points through
the PostgreSQL analysis agent, parser and binder, EXPLAIN decoder, metadata and
statistics collection, static rules, plan rules, index recommendations,
whole-query cost evaluation, and optional HypoPG evaluation.

Direct capability replacements include:

| Legacy capability | Active capability |
|---|---|
| large sequential scan | `PG.SEQUENTIAL_SCAN` |
| large explicit sort | `PG.EXPLICIT_SORT` |
| large aggregation | `PG.LARGE_AGGREGATION` |
| large materialization | `PG.LARGE_MATERIALIZATION` |
| large CTE scan | `PG.LARGE_CTE_SCAN` |
| unsafe `NOT IN` semantics | `PG.NOT_IN_SUBQUERY_NULL_SEMANTICS` |
| stale or missing statistics | structured metadata diagnostics |
| index candidates | `PG.INDEX_RECOMMENDATION` and whole-query what-if |

## Capabilities requiring a fresh implementation

The following legacy ideas remain useful, but must be implemented against the
active parser, binder, catalog, EXPLAIN, and evidence contracts. Legacy code
must not be copied without proving PostgreSQL semantics and evidence scope.

| Legacy rule area | Active status or target |
|---|---|
| external sort spill | planned `PG.SORT_DISK_SPILL` using supplied ANALYZE evidence |
| hash spill | planned `PG.HASH_BATCH_SPILL` using batches and temporary I/O evidence |
| filter after index scan | planned `PG.INEFFICIENT_INDEX_FILTER` |
| heavy or lossy bitmap scan | planned `PG.LOSSY_BITMAP_RECHECK` |
| join row estimate skew | planned `PG.CARDINALITY_MISESTIMATE` |
| ineffective partition pruning | planned `PG.PARTITION_PRUNING_INEFFECTIVE` |
| repeated correlated subplan | planned `PG.SUBPLAN_HIGH_LOOPS` |
| join-key type mismatch | planned catalog-backed join type rule |
| join key without a useful index | planned catalog and EXPLAIN-backed join index rule |
| expression, partial, trigram, and JSONB indexes | require operator-class, volatility, extension, and workload evidence |

Each migrated capability should start with positive, negative, boundary, and
evidence-scope tests. The implementation belongs in `pkg/postgresql`; public
contract changes belong in `pkg/analysis` only when they are database-neutral.

## Recovery

The pre-reconciliation repository snapshot is stored outside the repository as
`/Users/ken/git/sql-gunyu-backup-20260818-144555.tar.gz`. The standalone legacy
history is also stored as
`/Users/ken/git/sql-gunyu-old-pg-prototype-20260622.bundle`.
