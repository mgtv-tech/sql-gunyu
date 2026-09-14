# PostgreSQL 16/17 release notes

This release adds an independent PostgreSQL analysis pipeline and keeps the existing MySQL pipeline unchanged. PostgreSQL parser, semantic model, binder, metadata, EXPLAIN, optimizer, index model, renderer, cache, cost model, and what-if providers do not import the MySQL engine implementations.

## Supported versions and build requirements

- PostgreSQL 16 and 17 connected analysis, represented by `postgresql/16/v1` and `postgresql/17/v1`.
- PostgreSQL 16.14 and PostgreSQL 17.10 official images are the pinned release-matrix targets. Their image digests resolve, but a release is not evidenced for both profiles until the real matrix has run and its sanitized replay fixtures have been reviewed and committed.
- Go 1.22 or newer.
- `pg_query_go/v6.1.0` requires CGO. Linux CI needs a C compiler and libc development toolchain; cross-compilation must provide a compatible cross C compiler. `CGO_ENABLED=0` is not a supported PostgreSQL parser build.
- `pgx/v5.7.4` is pinned because it retains Go 1.22 compatibility.

## Capability publication

| Capability | Default state | Notes |
|---|---|---|
| Parser, static rules | SUPPORTED | Exactly one statement; `$n` ParamRef is UNAVAILABLE and returns `UnsupportedParameterizedSQL`. |
| JSON EXPLAIN | SUPPORTED | PostgreSQL 16/17 JSON plans; never uses EXPLAIN ANALYZE. Unknown extension nodes are DEGRADED with retained native attributes. |
| Metadata/statistics | SUPPORTED | Reads PostgreSQL catalogs, `pg_stats`, extended-statistics definitions, targets, maintenance freshness, indexes, visibility, and partition metadata. User-row sampling is not performed. Missing/stale inputs produce qualified diagnostics. |
| Dynamic rules | SUPPORTED | Uses native plan evidence; thresholds are estimates rather than measured execution behavior. |
| B-tree index suggestion | SUPPORTED | Equality/range/order keys, direction, NULL ordering, and INCLUDE. Existing general prefixes suppress redundancy. |
| GIN/GiST/SP-GiST/BRIN/Hash automatic action | DEGRADED | Recognized, but executable automatic recommendations are withheld. |
| Partial/expression index action | DEGRADED | No SQL action unless safety, immutability, predicate, operator class, and fingerprint applicability are proven. |
| Internal whole-query cost | SUPPORTED for declared shapes | Missing statistics, FDW/custom scans, or unknown operators become NOT_EVALUABLE/LOW confidence. It is not execution time. |
| HypoPG | UNAVAILABLE by default | `HypoPGPreferred` or `HypoPGRequired` is explicit opt-in. The extension must already exist; the library never runs `CREATE EXTENSION`. |

Effective capabilities intersect build, profile, runtime, and configuration constraints. `SUPPORTED`, `DEGRADED`, and `UNAVAILABLE` reasons are stable-sorted in the result.

## Cost calibration and limitations

The PostgreSQL internal model is fixed to revision `pg-cost-v4` and uses PostgreSQL 17 `REL_17_10` commit `25c49f3a4a742ba283f5cc43cc7f1d361552e917` as a formula reference. PostgreSQL 16 differences must be evidenced by reviewed native replay fixtures before release; synthetic structural goldens do not substitute for that evidence. The reference source is not linked at build or runtime. Historical `pg-cost-v1`, `pg-cost-v2`, and `pg-cost-v3` calibration results are not comparable with v4 results.

The real-index calibration creates controlled data in a disposable schema, runs `ANALYZE`, creates the exact project-rendered candidate, and compares the model with native EXPLAIN estimated total cost. Supported canonical Seq Scan and selective B-tree cases have a 30% maximum relative-error gate. The gate is skipped unless `SQL_GUNYU_POSTGRES_TEST_DSN` is explicitly set. It does not mean model cost is latency or that PostgreSQL will always choose the predicted design.

Known limitations include parameterized SQL, automatic non-B-tree/partial/expression actions, FDW/custom paths, untyped histogram interpolation, full PostgreSQL join-search reproduction, hash/sort spill internals, temporary/session-local objects, and actual runtime/locking/write-amplification measurement. All unsafe or unmodeled cases lower confidence or return `NOT_EVALUABLE_*` with a reason.

## Database permissions and safety

The connected role needs database `CONNECT`, schema `USAGE`, table `SELECT`, sufficient additional relation privileges for planning, `SELECT on pg_catalog`/statistics views as permitted by PostgreSQL, and permission to execute EXPLAIN for the submitted statement. If `pg_stats` is hidden because table `SELECT` is absent, connected analysis returns `INSUFFICIENT_PRIVILEGES`. RLS, effective role, search path, and consumed planner settings are part of planning identity.

Normal analysis only parses SQL, reads metadata/statistics, and executes EXPLAIN without `ANALYZE`. It does not run user DML/DDL, recommendation SQL, `ANALYZE`, `CREATE STATISTICS`, table sampling, schema changes, or extension installation. Existing persistent extended-statistics objects are consumed automatically; missing objects produce qualified DBA advice only when multiple value predicates make correlation relevant. Real DDL/DML and cleanup exist only in DSN-gated tests and fixture tooling for a dedicated disposable schema.

HypoPG uses one dedicated physical connection and one repeatable-read snapshot for native baseline and candidates. It calls only schema-qualified functions proven to belong to the installed extension, binds renderer-produced DDL as a function argument, resets between candidate sets, and uses an independent short cleanup context. Failed reset/rollback discards the underlying connection. Native intermediate results are never mixed with internal estimates.

## Verification entry points

- Offline: `go test ./pkg/postgresql/... ./tests/postgresql/... -count=1`
- Opt-in PostgreSQL: `make test-postgresql`
- Opt-in PostgreSQL without HypoPG: `make test-postgresql-no-hypopg`
- PG17 all-canonical physical-index comparison:
  `make test-postgresql-canonical-real-index`
- Opt-in HypoPG: `make test-postgresql-hypopg`
- Benchmarks: `make benchmark-postgresql`
- Fixture workflow and fixed image digests: `tests/postgresql/README.md`

## Current PostgreSQL 17 verification evidence

The current connected verification was run only against PostgreSQL 17.10;
PostgreSQL 16 was intentionally not run in this verification cycle. The
expected-major guard was set to 17, so a connection to another server major
would have failed before the mutating tests started.

- Native JSON EXPLAIN accepted all 45 PostgreSQL-specific canonical syntax
  statements. Setup lived in a transaction, submitted DML was only explained,
  and rollback left no test schema behind.
- The controlled Seq Scan calibration matched model/native total cost at
  `194.0000/194.0000`; the selective B-tree candidate matched at
  `8.3025/8.3000`.
- Whole-query what-if matched the same native baseline and candidate direction,
  with `0.03%` candidate relative error. These are estimated plan costs, not
  execution times.
- The no-HypoPG matrix passed for both default and explicit disabled modes.
  The connected Agent returned only the internal provider identity, evaluated
  a baseline and candidate, emitted no fallback warning, initialized no HypoPG
  provider, and created no physical index.
- HypoPG same-session visibility, cross-session isolation, reset, fallback,
  required-mode, and cleanup checks passed on the same PostgreSQL connection.
- The final independent catalog audit found no `sql_gunyu_*` schema or
  `idx_pg_*` index residue.

No canonical case is promoted to `CALIBRATED_30_PERCENT` from this run because
that classification requires reviewed evidence for both PostgreSQL 16 and 17.
The complete dual-profile replay fixture set also remains pending.

Release benchmark evidence on Darwin/arm64 (Apple M2, five runs, median):
PostgreSQL complex parse `187977 ns/op`, `43025 B/op`, `789 allocs/op`;
internal whole-query single relation `992.0 ns/op`, `1328 B/op`, `16 allocs/op`;
three-way join `1750 ns/op`, `1360 B/op`, `18 allocs/op`; shared CTE
`1653 ns/op`, `1440 B/op`, `21 allocs/op`; window ordering `1388 ns/op`,
`1360 B/op`, `18 allocs/op`; and the bounded maximum candidate set
`23214 ns/op`, `37920 B/op`, `247 allocs/op`.

Compared with the earlier PostgreSQL parser record (`172627 ns/op`, `41945
B/op`, `955 allocs/op`), the expanded query-block/native-node retention costs
8.9% more wall time and 2.6% more bytes while reducing allocation count by
17.4%. CPU profiling found the regression in protobuf oneof field scanning;
the walker now resolves the single populated `pg_query.Node` field directly.
That reduced the observed pre-fix result in this review from `669143 ns/op` to
the value above without changing any canonical AST/binder result. The residual
wall-time increase remains documented rather than being hidden by a semantic
shortcut. Internal single-relation time and bytes changed by 3.8% and 2.5%,
with allocation count unchanged.

The unchanged MySQL parser benchmarks were rerun against the Goal 0 medians:
complex SELECT `6187 ns/op` versus `6551` baseline, CTE `6089` versus `6126`,
and window query `4134` versus `4150`; allocations remained exactly
`16672/192`, `16024/191`, and `11152/125`. No MySQL benchmark regressed by 5%.
