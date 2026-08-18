# PostgreSQL Goal 0: MySQL Baseline

This document records the MySQL regression and performance baseline captured
before the PostgreSQL implementation. PostgreSQL work must not modify or wrap
the existing MySQL pipeline.

## Snapshot

- Date: 2026-07-25
- Git revision: `ef865504ab3f922971f0f01e3d480213391b9bec`
- Branch: `master`
- Host used for the performance sample: Apple M2, Darwin/arm64
- Go toolchain used for the performance sample: Go 1.25.10
- MySQL integration DSN: not configured; opt-in real-database tests skipped

Protected API and fixture checksums at this revision:

| Surface | SHA-256 |
|---|---|
| `sqlgunyu.go` | `5a352887b4dfc658edfdd4f28fcf7cc4183ca4492de0e598812d12a4c061c688` |
| `pkg/mysql/agent.go` | `5ccf345beac1696cea6435f96007cce150acbf122c689df65edba1a9a995fa90` |
| `docs/openapi.yaml` | `d5950b261c993a849ee1efb66ef49cbd3ea7eb2dbf191b774b9f1354c937eec8` |
| Sorted checksum stream for 76 MySQL optimizer golden and replay-fixture files | `9387785bac82122c9852965b3cb5d708a9f4c3bf5939fc629d479b33ef014e6c` |

The aggregate fixture digest is produced with:

```bash
rg --files pkg/mysql/optimizer/testdata tests/mysql/workloads/fixtures \
  | sort \
  | xargs shasum -a 256 \
  | shasum -a 256
```

## Regression Baseline

The following commands passed:

```bash
go test ./pkg/mysql/... -count=1
go test ./tests/mysql/... -count=1 -v
go test ./... -count=1
```

With `SQL_GUNYU_MYSQL_TEST_DSN` unset, the two real-database audit tests in
`tests/mysql` explicitly skipped. Offline mysqlplanbench canonical workload,
fixture replay, determinism, and calibrated-cost tests passed.

The protected golden surfaces are:

- `pkg/mysql/optimizer/testdata/global_cost_golden/`;
- `pkg/mysql/optimizer/testdata/global_cost_what_if_golden/`;
- `tests/mysql/workloads/fixtures/`;
- `docs/openapi.yaml` and the existing top-level/MySQL public APIs.

Golden files must not be regenerated merely to accommodate PostgreSQL work.

## Performance Baseline

Command:

```bash
go test ./pkg/mysql/parser -run '^$' \
  -bench '^(BenchmarkConvertComplexSelect|BenchmarkConvertSelectWithCTE|BenchmarkConvertSelectWithWindowFunc)$' \
  -benchmem -count=5
```

The table records the median time from five samples. Allocation values were
identical in all five samples.

| Benchmark | Median ns/op | B/op | allocs/op |
|---|---:|---:|---:|
| `BenchmarkConvertComplexSelect-8` | 6,551 | 16,672 | 192 |
| `BenchmarkConvertSelectWithCTE-8` | 6,126 | 16,024 | 191 |
| `BenchmarkConvertSelectWithWindowFunc-8` | 4,150 | 11,152 | 125 |

Performance comparisons must use the same host and toolchain where practical.
A time or allocation regression greater than 5% requires investigation and an
explicit explanation; allocation changes should also be compared directly
because timing noise can exceed 5% on a shared workstation.
