# MySQL Tests

This directory contains all test resources that depend on MySQL or MySQL-collected results. Regular Go unit tests still live alongside their implementation packages so `go test ./...` can run offline by default.

```text
tests/mysql/
├── audit_integration_test.go   # MySQL audit integration tests
├── bootstrap/init.sql          # Disposable test schema initialization script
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
