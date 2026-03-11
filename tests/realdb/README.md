# Real DB Audit Tests

This suite is intentionally split into two phases:

1. Manual initialization (run once or when you want to rebuild fixtures)
2. Automated audit regression tests (run repeatedly, no re-init)

## 1) Manual initialization

Set DSN first:

```bash
export SQL_GUNYU_REALDB_DSN='root:root@tcp(127.0.0.1:3306)/test_gunyu?charset=utf8mb4&parseTime=True&loc=Local'
```

Run initializer program:

```bash
go run ./cmd/realdbinit
```

The initializer executes [tests/realdb/bootstrap/init_test2.sql](/Users/ken/go/src/git.imgo.tv/ft/sql-gunyu/tests/realdb/bootstrap/init_test2.sql) and seeds large fixture tables:
- `users` (>= 50k)
- `orders` (>= 200k)
- `logs` (>= 200k)

## 2) Automated regression tests

```bash
go test ./tests/realdb -run TestRealDBAuditCases -count=1 -v
```

Important:
- Tests do not initialize data.
- Tests only verify fixture readiness and then run SQL checks.
- Each SQL is a separate subtest, so pass/fail is visible per SQL.

## Where SQL + expectations live

All SQL and expected `issue`/`suggestion` assertions are in code:
- [tests/realdb/audit_realdb_test.go](/Users/ken/go/src/git.imgo.tv/ft/sql-gunyu/tests/realdb/audit_realdb_test.go)

Add/modify cases in `realDBAuditCases`.
