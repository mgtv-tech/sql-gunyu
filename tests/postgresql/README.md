# PostgreSQL integration and fixture workflow

The MySQL-aligned canonical workload, index recommendation, cost golden,
offline replay, real-index calibration, and HypoPG test design is documented in
[`docs/postgresql_test_plan.md`](../../docs/postgresql_test_plan.md).

PostgreSQL integration is opt-in and must target a disposable database. Set `SQL_GUNYU_POSTGRES_TEST_DSN` in the invoking shell; never commit or print its value. Every mutating test/tool creates a named disposable schema and removes it with `t.Cleanup` or an equivalent deferred cleanup.
Set `SQL_GUNYU_POSTGRES_EXPECT_MAJOR` to `16` or `17` when running a fixed-major
job; the connected tests fail if that major does not match the server.
Pure connected tests use the `postgresql_integration` build tag and are excluded
from ordinary `go test ./...`. `make test-postgresql` runs only the read-only
catalog and native EXPLAIN smoke. `make test-postgresql-matrix` runs the
version-wide connected suite and finishes with a separate catalog audit that
fails if any `sql_gunyu_*` schema or `idx_pg_*` index remains.
The PG17 canonical capture test still shares normalization helpers with its
offline Golden in the same test file; without a DSN it performs one explicit
skip and never opens a connection.

Destructive tests accept loopback and Unix-socket DSNs by default. A remote
target is rejected unless it is separately authorized with
`SQL_GUNYU_POSTGRES_ALLOW_REMOTE_DDL=1`; use that override only for an
explicitly disposable remote database. Mutating harnesses also require an
explicit database name and a `sql_gunyu_*` schema.

As with the MySQL test layout, reusable Go helpers live under
`internal/postgresqltestenv` and `internal/postgresqltestworkload`.
`tests/postgresql/workloads` contains only the canonical manifest and reviewed,
versioned fixture data; cross-module PostgreSQL integration tests live directly
under `tests/postgresql`.

The canonical manifest, safety helpers, and bulk-loader schema contract run
offline:

```bash
go test ./internal/postgresqltestworkload ./internal/postgresqltestenv \
  ./tests/postgresql/bulkload -count=1
```

The optimizer suite executes all 49 `PG-IDX-*` recommendation cases. The
canonical workload contains 67 cost/plan cases plus 45 PostgreSQL-specific SQL
syntax cases. The cost suite executes all 112 entries and compares their complete,
normalized whole-query plan trees with
`pkg/postgresql/cost/testdata/canonical_global_cost.golden.json`. Reversed
relation, candidate, and statistics input must produce byte-identical
snapshots. Each entry is also locked by an independent snapshot under
`pkg/postgresql/cost/testdata/global_cost_golden/canonical/`; missing or stale
per-case files fail the suite. These synthetic structural goldens do not establish native numeric
calibration; only reviewed PostgreSQL 16/17 replay evidence can do that.

When a real DSN is configured, `TestCanonicalPostgreSQLSyntaxPlansOnRealServer`
uses native JSON EXPLAIN for all 45 PostgreSQL-specific statements on the
major selected by `SQL_GUNYU_POSTGRES_EXPECT_MAJOR`. Its setup DDL lives in an
uncommitted transaction, submitted DML is never executed, and rollback plus a
catalog assertion proves cleanup.

After reviewing an intentional model change, regenerate only the PostgreSQL
whole-query golden and immediately rerun it without the update flag:

```bash
SQL_GUNYU_UPDATE_POSTGRES_GOLDEN=1 go test ./pkg/postgresql/cost -run '^TestCanonicalGlobalCostMatrixGolden$' -count=1
go test ./pkg/postgresql/cost -run '^TestCanonicalGlobalCostMatrixGolden$' -count=1
```

The pinned multi-architecture Docker Official Image targets are listed below. Their manifests have been checked to resolve; that is not a substitute for running the real matrix and committing reviewed replay evidence:

| Profile | Patch evidence | Image |
|---|---|---|
| `postgresql/16/v1` | PostgreSQL 16.14 | `postgres:16-bookworm@sha256:92620daddcd947f8d5ab5ba66e848702fe443d87fed30c4cea8e389fd78dfc55` |
| `postgresql/17/v1` | PostgreSQL 17.10 | `postgres:17-bookworm@sha256:4f736ae292687621d4dbe0d499ffd024a36bd2ee7d8ca6f2ccd4c800f047b394` |

The scheduled workflow also checks floating `postgres:16-bookworm` and `postgres:17-bookworm` tags for new patch behavior; floating results do not rewrite committed fixtures or block offline tests.

## Run tests

After starting a dedicated PostgreSQL 16 or 17 instance and exporting the DSN:

```bash
make test-postgresql         # read-only catalog and EXPLAIN smoke
make test-postgresql-matrix  # connected version matrix and calibration
```

For a single-major run, also set `SQL_GUNYU_POSTGRES_EXPECT_MAJOR` to that
major. The current connected verification scope is PostgreSQL 17 only;
PostgreSQL 16 remains untested for this cycle and must not be inferred from the
PostgreSQL 17 result.

The smoke target proves connection, version/profile selection, catalog identity,
and native EXPLAIN without creating schema objects. The matrix target adds
Agent integration, the 45-statement native syntax matrix, real-index access-path
calibration, whole-query direction/calibration, and residue auditing. Supported
canonical cases must remain within 30% of PostgreSQL native EXPLAIN estimated
total cost.

The default connected path does not use HypoPG. Run its focused suite with:

```bash
make test-postgresql-no-hypopg
```

This verifies both the default configuration and an explicit
`HypoPGDisabled` configuration through the complete connected Agent pipeline.
It requires the public provider identity to remain
`SQL_GUNYU_POSTGRESQL_INTERNAL`, rejects provider-fallback warnings, confirms
that no HypoPG provider is initialized, compares the internal model with native
plans backed by a controlled physical index, and finishes with the independent
managed-object residue audit. The test remains valid even if HypoPG happens to
be installed on the server because extension use is disabled before Agent
initialization.

To compare the internal provider against physical PostgreSQL indexes for every
SQL statement in the canonical manifest, run:

```bash
make test-postgresql-canonical-real-index
```

The PG17-only matrix captures 112 native baseline plans and creates, explains,
and removes all 53 declared B-tree candidates one at a time. While each real
index still exists, the matrix recollects catalog metadata/statistics and has
the internal model replay the native post-index plan, so before/after native
and internal costs are compared at the same physical stage. Set
`SQL_GUNYU_POSTGRES_REAL_INDEX_REPORT` to an absolute path to emit the sanitized
per-case JSON report. Set `SQL_GUNYU_POSTGRES_REAL_INDEX_MARKDOWN_REPORT` to an
absolute path to emit the Chinese per-case comparison table and plan mismatch
details. SQL submitted by the workload, including DML, is only
passed to EXPLAIN without ANALYZE. The matrix does not initialize or call
HypoPG. The current reviewed summary is in
[`docs/postgresql_pg17_internal_real_index_report.md`](../../docs/postgresql_pg17_internal_real_index_report.md),
with a complete Chinese report in
[`docs/postgresql_pg17_canonical_test_report_zh.md`](../../docs/postgresql_pg17_canonical_test_report_zh.md),
with exact per-case evidence in the adjacent JSON file. A green lifecycle test
proves complete capture and cleanup; direction/error fields in the report state
whether the cost model agrees with PostgreSQL and must not be treated as green
calibration by implication.

The exact Golden test is fully offline:

```bash
go test ./pkg/postgresql/cost \
  -run '^TestCanonicalPG17PhysicalReplayGolden$' -count=1
```

It reads the versioned workload fixture
`tests/postgresql/workloads/fixtures/postgresql-17.10/canonical_pg17_physical_replay.input.json`, which
contains normalized before/after plan trees, planner settings, sanitized base
metadata/statistics, and per-candidate index metadata deltas. The internal
model recomputes all 112 baseline and 53 post-index results without opening a
database or reading a DSN, then compares them with
the adjacent `canonical_pg17_physical_replay.golden.json`. The test also binds
every case and candidate identity to the canonical manifest. Unlike pure
internal-model snapshots under `pkg/postgresql/cost/testdata`, these two files
live with the workload fixtures because their source of truth is a real PG17.10
capture. The executable assertion stays in the cost package so it can exercise
the package's unexported physical-plan model without expanding the public API.

The connected matrix is now only the integration/capture freshness test. To
accept an intentional PG17.10 planner, metadata, or model change, regenerate
both the offline input and expected Golden with the connected test, then rerun
the connected and offline tests without the update flag:

```bash
SQL_GUNYU_UPDATE_POSTGRES_GOLDEN=1 \
go test ./pkg/postgresql/cost \
  -run '^TestCanonicalPG17InternalProviderAgainstRealIndexes$' -count=1

go test ./pkg/postgresql/cost \
  -run '^TestCanonicalPG17InternalProviderAgainstRealIndexes$' -count=1

env -u SQL_GUNYU_POSTGRES_TEST_DSN \
go test ./pkg/postgresql/cost \
  -run '^TestCanonicalPG17PhysicalReplayGolden$' -count=1
```

Only the capture/freshness commands require the PostgreSQL DSN and
expected-major variables. The final offline command must pass with the DSN
removed. Review the input and per-case expected-output diffs before committing
an update; do not update them merely to make a new PostgreSQL image pass.

To rebuild the reviewed large canonical schema, use the separately armed
destructive loader. It creates type-correct PostgreSQL columns, ordinary and
UNLOGGED tables, range partitions, an identity table, and a loopback
`postgres_fdw` Foreign Table:

```bash
SQL_GUNYU_POSTGRES_REBUILD_BULK=1 \
go run ./tests/postgresql/bulkload -major 17 -schema sql_gunyu_bulk
```

The normal PostgreSQL DSN and expected-major variables are required. The
loader drops and recreates only the explicitly selected `sql_gunyu_*` schema
and its matching managed foreign server. It disables background autovacuum for
the deterministic fixture, performs controlled `VACUUM (ANALYZE)`, and leaves
`pg_unanalyzed_orders` deliberately without statistics.

Run the separate full bulk matrix without dropping or repopulating that schema:

```bash
SQL_GUNYU_POSTGRES_BULK_SCHEMA=sql_gunyu_bulk \
SQL_GUNYU_POSTGRES_BULK_CASE_SET=full \
SQL_GUNYU_POSTGRES_BULK_REPORT=/absolute/path/to/report.json \
go test ./pkg/postgresql/cost \
  -run '^TestCanonicalPG17BulkLoadAgainstRealIndexes$' -count=1 -v
```

The matrix counts physical table rows exactly, never drops or repopulates the
selected schema, creates only declared `idx_pg_*` candidates, and requires the
complete pre-existing index-name set to be restored. The reviewed
`sql_gunyu_pg_load.sql_gunyu_bulk` run covers all 112 canonical SQL statements
and all 53 candidates over 19,820,000 rows; schema-contract mismatches are 0.
See
[`docs/postgresql_pg17_bulk_load_report_zh.md`](../../docs/postgresql_pg17_bulk_load_report_zh.md).

HypoPG is a separate opt-in target. The database must already have the extension installed and the test role must be allowed to execute its functions:

```bash
make test-postgresql-hypopg
```

No target installs HypoPG. The HypoPG suite uses `SQL_GUNYU_POSTGRES_TEST_DSN`
for the PostgreSQL instance and probes the extension on that same connection;
there is no separate HypoPG DSN. A missing PostgreSQL DSN or extension causes
an explicit skip in `go test`; Make targets reject a missing DSN before starting.
