# MySQL Tests

## Permanent Cost Qualification Contracts

Run `make test-mysql-cost-contracts` for the offline qualification contracts
and the maintained stage-test inventory. This includes the sqlmock measurement
regression without an integration tag. `make test-mysql-cost` and
`make test-mysql-offline` include these checks; the latter still runs the
unchanged recorded fixture replay gate.

The 13 `cost.design.*` subtests check design definitions, not real-server
adoption or runtime improvements. Real native-plan checks, checksums, ABBA
measurements, and cleanup remain in the explicitly authorized, tagged harness.
Private historical replay is not a default offline fixture source. See the
[Step 5 report](../../docs/changes/offline-acceptance-consolidation/STEP-5-REPORT.md)
for migration identities, preserved failures, and validation scope.

This directory contains all test resources that depend on MySQL or MySQL-collected results. Regular Go unit tests still live alongside their implementation packages so `go test ./...` can run offline by default.

```text
tests/mysql/
├── audit_integration_test.go   # MySQL audit integration tests
├── bootstrap/init.sql          # Disposable test schema initialization script
├── cmd/live_acceptance/        # Explicitly authorized live harness and offline safety tests
└── workloads/
    ├── canonical.yaml          # Versioned SQL workload shared across test layers, with 51 cases
    ├── fixtures/               # Sanitized MySQL reference data and offline replay data
    └── results/                # Local generated artifacts, not committed
```

## Unified test entry

Use the repository Makefile as the canonical local entry point:

```bash
make ci-fast        # fast offline checks: vet, go test ./..., fixture replay, diff check
make ci             # full offline PR checks: ci-fast plus race
make test-golden    # GlobalCost plan and public what_if snapshots
make test-fixtures  # replay committed MySQL 8.0.45 fixtures without MySQL
make test-race      # race tests for MySQL and PostgreSQL packages
make benchmark-mysql # parser and shared-cache allocation/timing evidence
```

The default CI pipeline runs only offline regressions and race checks. Real
MySQL validation remains opt-in because it may create/drop tables or indexes.

## Declarative acceptance and grouped assets

Test-asset consolidation is complete; product acceptance is not necessarily
passing. Existing failures remain enabled and do not prevent maintaining the
unified test system.

```sh
make test-mysql-static
make test-mysql-dynamic
make test-mysql-analyze
make test-mysql-fixture-lint
make test-matrix-lint
make test-mysql-analyze CASE=matrix.candidate
make test-mysql-offline
```

The 483 scenarios are stored in 19 category files, not one file per case:

- `testdata/scenarios/static/`: rule families and reviewed message cases.
- `testdata/scenarios/dynamic/metadata.json`: 40 metadata rule scenarios.
- `testdata/scenarios/shared/`: metadata, request options, faults, relations,
  candidates, safety, and evidence shared by Dynamic and Analyze.
- `testdata/scenarios/live/{rules,indexes}.json`: 90 live rule contracts and
  52 live index contracts. These are assets, not offline acceptance runs.

Each file is `{"schema_version":1,"cases":[...]}`. Add a full case object to the
owning category, retain a stable semantic ID, and update
`testdata/coverage/spike.json` deliberately. A new case normally needs no Go
file. Catalog/statistics/variant files remain separately reusable named inputs.
The loader validates every group and member before applying a literal `CASE` ID
prefix. Empty groups, duplicate IDs, invalid unselected cases, missing assets,
and zero matches fail. All named runs of a selected case execute.

There are 341 offline scenarios: 271 Static, 61 Dynamic, and 42 Analyze runs
(some scenarios feed multiple suites). All original 1,065 offline assertions are retained, with 34 added assertions (1,099 total).
The 142 live contracts have no offline expectations and are never turned into
passes by a synthetic `live_evidence_required` error. Fixture lint and release
adapter tests check their ownership and projection, not real-server behavior.
Selecting `CASE=dynamic.live.` in an offline suite fails with zero matches.

The old static runner and embedded dynamic tables are deleted. The retained
legacy dynamic program loads the same grouped live assets, but is not a
qualification oracle. Unconditional success text has been removed, failing/gap
records and unverified cleanup return nonzero, and the result explicitly says
release qualification is not established. Do not execute it as offline acceptance. Its
real-server operations require separate authorization and safety review.
PostgreSQL tooling is unchanged.

The aggregate rejects a nonempty CASE, attempts every offline stage even when
an earlier stage fails, and returns nonzero if any stage fails. It runs cost
contracts, owning MySQL packages, fixture lint/runners, live-asset/safety unit
tests, and the unchanged recorded replay. It never runs a release main program.

The sampled-statistics follow-up adds a shared synthetic distribution, a two-row
boundary, an existing-index variant, and positive recommendations for synthetic
MySQL 8.0.45/8.4.0 protocol inputs. Run them with
`make test-mysql-analyze CASE=statistics.sampled` or the Dynamic counterpart.
These cases read raw rows through the real collector; they do not inject NDVs,
histograms, optimizer decisions, or reports. Public statistics remain PARTIAL
under the current report contract. Complete evidence matrices, recorded version
coverage, and product replay fixes remain follow-up work. See
[the follow-up report](../../docs/changes/offline-acceptance-consolidation/FOLLOW-UP-REPORT.md).

The legacy live program now lives in `cmd/live_acceptance/`, alongside the other
MySQL test infrastructure. Its repository-root command is
`go run ./tests/mysql/cmd/live_acceptance`; run it only after separate live-database
authorization and safety review. The offline aggregate runs this package's unit
tests, not its `main` function. Historical reports and migration source identities
retain their original paths; existing `tests/release/results/` artifacts are not
moved or deleted. External scripts using the old command path must be updated.

The legacy live program no longer reads personal configuration or retargets a
DSN. It requires the explicit DSN to select its dedicated fixture database,
`SQL_GUNYU_MYSQL_LIVE_AUTHORIZED=true`, and a new directory named by
`SQL_GUNYU_MYSQL_LIVE_OUTPUT`. Remote DDL still requires separate authorization.
It verifies the live contracts' exact MySQL 8.0.46 version before initialization.
Retaining datasets leaves cleanup unverified and the case gate nonzero; explicit
`SQL_GUNYU_FINAL_CLEANUP=true` checks drops and the remaining-object audit.
These guards do not authorize a run or establish full mutation/checksum safety;
review the legacy harness before any real-server use.

## Environment Variables

General MySQL integration tests use:

```bash
export SQL_GUNYU_MYSQL_TEST_DSN='user:***@tcp(127.0.0.1:3306)/test_gunyu?charset=utf8mb4&parseTime=True&loc=Local'
```

The shadow backend uses a separate variable because it temporarily creates and drops invisible indexes:

```bash
export SQL_GUNYU_MYSQL_SHADOW_DSN='user:***@tcp(127.0.0.1:3306)/test_gunyu_shadow?charset=utf8mb4&parseTime=True&loc=Local'
```

All MySQL helpers that can execute DDL or DML require an explicit database
whose name contains a disposable token such as `test`, `shadow`, `scratch`,
`sandbox`, `bench`, or `tmp`. Loopback and Unix-socket targets are accepted by
default. A remote disposable target is rejected unless it has been separately
authorized:

```bash
export SQL_GUNYU_MYSQL_ALLOW_REMOTE_DDL=true
```

This switch does not relax disposable-schema validation. Never set it for a
shared, staging, or production database.

## Audit Integration Tests

The initialization script contains `DROP TABLE`, so run it only against a disposable dedicated test schema:

```bash
make mysql-init
make test-mysql         # one connected audit smoke
make test-mysql-matrix  # complete audit and cost calibration matrix
```

Initialization is only needed for the first run or when fixtures need to be rebuilt. The tests only check whether fixtures are ready and do not rebuild data automatically.

The audit integration files and cost-model real-database calibration use the
`mysql_integration` build tag and are excluded from ordinary `go test ./...`
runs. AST-provable audit and language-selection cases live in `pkg/mysql` and
run offline. `make test-mysql` is the minimal connected contract; use
`make test-mysql-matrix` only when complete live calibration is required.

Run the shadow invisible-index backend separately because it requires its own
schema and creates temporary invisible indexes:

```bash
make test-shadow
```

## Canonical SQL workload

`workloads/canonical.yaml` is a versioned SQL benchmark shared by the parser, audit tests, cost model, EXPLAIN comparisons, and real-database benchmarks. Each case uses a stable ID and declares its title, tags, base tables, and candidate indexes. Test-layer-specific issues, plan trees, costs, or MySQL results are still managed by each layer's expectation, golden, or fixture data keyed by case ID, avoiding coupling assertions from different layers into one file.

Workload IDs are stable fixture keys. Existing prefixes are kept for
compatibility: `GC-S` single-table/selectivity cases, `GC-J` joins, `GC-Q`
subqueries, `GC-O` ordering, `GC-W` writes/window-like historical cases, and
`GCX-*` extended coverage such as CTE, DML, NULL, partition, predicate,
set-operator, and window cases.

Precise unit tests for invalid SQL, location information, positive and negative rule cases, and unsafe or unbounded DML should remain in the corresponding implementation packages. The canonical workload keeps only representative, EXPLAIN-only DML and NULL/outer-join boundaries that provide cross-layer coverage. Do not reduce assertion precision just to reuse the workload.

## GlobalCost

Default development regressions do not require MySQL:

```bash
make test-golden
make test-fixtures
```

When MySQL reference data needs to be collected again, use a disposable schema and run the benchmark explicitly:

```bash
go run ./tests/mysql/mysqlplanbench \
  -cases tests/mysql/workloads/canonical.yaml \
  -output tests/mysql/workloads/results/<run-id>
```

For more details on scope and fixture constraints, see [`fixtures/README.md`](./workloads/fixtures/README.md) and [`docs/global_cost_offline_regression.md`](../../docs/global_cost_offline_regression.md).
