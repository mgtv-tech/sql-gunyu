# 09 - Production Safety, Read-Only Boundary & Zero-Residue Audit Test Report

> Return to main report: [TEST_REPORT.md](../TEST_REPORT.md)

## Basic Information

| Field | Content |
| --- | --- |
| Current Status | `PASS` |
| Execution Time | 2026-11-26 17:14–17:36 PST |
| Git Commit | `41838e6` (including tested workspace changes) |
| Toolchain / Host | `go1.25.10 darwin/arm64` (`Darwin arm64`) |
| Audit Scope | Library runtime read-only paths + MySQL / PostgreSQL live-database cleanup audits (linked with 03 / 05) + sensitive information sanitization & temporary artifact boundary audits |

## Test Objectives & Acceptance Criteria

- **Production Read-Only Boundary**:
  - The library's core analysis path executes only SQL parsing, metadata/statistics read-only queries, and native `EXPLAIN` **without `ANALYZE`**;
  - Never executes caller-provided DML/DDL, and never automatically applies recommended index DDL;
  - Behaves as expected under restricted read-only account scenarios (graceful degradation rather than crash or privilege escalation).
- **Live Database Zero Residue**:
  - PostgreSQL: with `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1` enabled, execute `TestPostgreSQLManagedObjectsAreFullyCleaned` to confirm zero residual `sql_gunyu_*` schemas, temporary roles, or `idx_pg_*` indexes;
  - MySQL: confirm zero residual temporary test indexes, temporary tables, or abnormal lock waits after live integration and qualification tests.
- **Sensitive Information & Artifact Boundaries**:
  - Confirm that code, logs, Golden files, fixtures, and documentation contain no authentic DSNs, passwords, production database names/hostnames, or sample data rows;
  - Confirm that local execution artifacts such as `tests/*/workloads/results/` are not mistakenly committed to the repository.

## Standard Execution Commands

```bash
# 1. PostgreSQL test environment safety validation (offline)
go test -v ./internal/postgresqltestenv -count=1

# 2. MySQL offline safety boundary and live_acceptance safety unit test (never triggering real DB writes)
go test -v ./tests/mysql/cmd/live_acceptance -count=1

# 3. MySQL / PostgreSQL EXPLAIN read-only prefix and HypoPG session isolation safety regression
go test -v ./pkg/mysql/explain -run 'Safety|Explain' -count=1
go test -v ./pkg/mysql -run 'Safety|ReadOnly|Explain' -count=1
CASE=matrix.safety make test-mysql-dynamic
go test -v ./pkg/postgresql/explain -run 'Safety|Explain|ReadOnly|Analyze' -count=1
go test -v ./pkg/postgresql/cost/native_hypopg -count=1

# 4. Confirm workspace and staging area contain no uncommitted temporary outputs or sensitive configs
git status --short
make check-no-archive-go
git ls-files tests/mysql/workloads/results/ tests/postgresql/workloads/results/
git check-ignore -v tests/mysql/workloads/results/ tests/postgresql/workloads/results/

# 5. Production code read-only execution and sensitive credential static scanning
grep -rn --include='*.go' --exclude='*_test.go' -i 'EXPLAIN.*ANALYZE' pkg/mysql/ pkg/postgresql/
grep -rn --include='*.go' --exclude='*_test.go' -E '\.(Exec|ExecContext|Query|QueryContext|QueryRow|QueryRowContext)\(' pkg/mysql/ pkg/postgresql/
```

## Audit Checklist

| Audit Item | Verification Method | Status | Evidence / Notes |
| --- | --- | --- | --- |
| Analysis path contains no `EXPLAIN ANALYZE` | Static code scan + unit tests in `pkg/mysql/explain`, `pkg/mysql`, `pkg/postgresql/explain`, `internal/postgresqltestenv` | `PASS` | Zero `EXPLAIN ANALYZE` executions in non-test code; MySQL `ValidateExplainSQL` intercepts `ANALYZE`/conditional comment bypasses/multi-statements/NUL (`TestAgentExplainRejectsUnsafePayloadsBeforeDatabaseAccess` 12 subtests + `TestConnectedAnalyzeDoesNotExecuteExplainForConditionalCommentBypass` 2 subtests all pass); PG `ExplainPrefix` fixed as `EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE) ` and verified via `parser.Parse` |
| No execution of caller DML/DDL or suggested DDL | Complete audit of `Exec/Query` call sites + `TestDMLReadOnly` + `CASE=matrix.safety make test-mysql-dynamic` + `native_hypopg` unit tests | `PASS` | Normal analysis path executes only read-only metadata/statistics queries, read-only session settings (`USE`/`RESET ROLE`/`RESET row_security`/`set_config('search_path',...)`), and `EXPLAIN` without `ANALYZE`; PG HypoPG invokes `hypopg_create_index` strictly within `REPEATABLE READ` transaction + `SAVEPOINT` and calls `hypopg_reset()` + `ROLLBACK` at completion (15 top-level tests pass, `0.016s`); MySQL `shadow_mysql_backend.go` triggered only when an independent Shadow DB is explicitly configured |
| Remote unauthorized DDL interception (PG/MySQL test frameworks) | `go test -v ./internal/postgresqltestenv -count=1` + `go test -v ./tests/mysql/cmd/live_acceptance -count=1` | `PASS` | `internal/postgresqltestenv` 7 top-level tests pass (`0.017s`, 0 Skip), covering remote DSN rejection, missing dbname/unsafe schema/quote injection interception, strict major version verification, and forbidden statement blocking; `live_acceptance` fully passes (`0.172s`, 0 Skip), covering mandatory explicit authorization, missing DSN rejection, mandatory error on cleanup failure, and prohibition of unconditional success outputs |
| PG 16 / PG 17 live DB zero-residue audit | Cross-referenced with `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1` results in [05-postgresql-live.md](05-postgresql-live.md) | `PASS` | On PG `16.14` and `17.10`, after both Stage A (No HypoPG) and Stage B (With HypoPG `1.4.5`), `TestPostgreSQLManagedObjectsAreFullyCleaned` passed (0 Skip); zero residual `sql_gunyu_*` schemas, temporary roles, or `idx_pg_*` indexes; 6 temporary PG containers (incl. recreated instances) destroyed |
| MySQL live DB test object cleanup confirmation | Cross-referenced with `test-mysql-live` cleanup results in [03-mysql-live.md](03-mysql-live.md) | `PASS` | Post-test `SHOW DATABASES` on MySQL `8.0.45`, `5.7.44`, and `8.4.13` showed zero residual `sgy_ixlab_*` schemas; qualification and Shadow databases had zero leftover tables post sub-stage, Shadow invisible index count was 0; test containers destroyed |
| Zero sensitive data leakage (DSN/credentials/sample rows) | Repo-wide regex scan + staged/unstaged `git diff` re-scan | `PASS` | Scanned `pkg/`, `internal/`, `tests/`, `docs/`, `examples/`; credential format matches across 13 files were all examples, placeholders, or synthetic test constants; current workspace `git diff` and `git diff --cached` show zero authentic DSN/password/private key/sample row leakage |
| No temporary artifacts committed (`workloads/results/`, etc.) | `git status --short` + `make check-no-archive-go` + `git ls-files` + `git check-ignore -v` | `PASS` | `make check-no-archive-go` exit code `0`; `tests/{mysql,postgresql}/workloads/results/` ignored in `.gitignore` lines 37–38 and `git ls-files` is empty; workspace contains no coverage files, `.log` files, database dumps, or real configuration files pending commit |

## Detailed Evidence & Anomaly Analysis

- **Offline Safety Test Duration & Skip Statistics**:
  - `internal/postgresqltestenv`: `PASS` (`0.017s`, 0 Skip)
  - `tests/mysql/cmd/live_acceptance`: `PASS` (`0.172s`, 0 Skip)
  - `pkg/mysql/explain` (`Safety|Explain`): `PASS` (0 Skip)
  - `pkg/mysql` (`Safety|ReadOnly|Explain`): `PASS` (`0.033s`, 0 Skip)
  - `CASE=matrix.safety make test-mysql-dynamic`: `PASS` (`tests/mysql/dynamic` `0.1s` + `pkg/mysql/optimizer` `0.025s`, 0 Skip)
  - `pkg/postgresql/explain` (`Safety|Explain|ReadOnly|Analyze`): `PASS` (`0.019s`, 0 Skip)
  - `pkg/postgresql/cost/native_hypopg`: `PASS` (`0.016s`, 0 Skip)
- **Local Host Note (Non-release blocking)**:
  - `tests/mysql/workloads/results/` exists as a historical local directory on the developer machine, ignored by `.gitignore` and untracked by Git; `make check-no-archive-go` confirms zero stray `.go` files within it.

```text
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv	0.017s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/cmd/live_acceptance	0.172s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql	0.033s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/dynamic	0.1s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer	0.025s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain	0.019s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg	0.016s
make check-no-archive-go -> exit 0
git ls-files tests/mysql/workloads/results/ tests/postgresql/workloads/results/ -> (empty)
git diff / git diff --cached credential scan -> CLEAN
```

## Conclusion & Backfill Summary

- **Section Conclusion**: `PASS` (All 7 production safety, read-only boundary, live DB zero-residue, and sanitization/artifact boundary audits passed with 0 failures, 0 Skips).
- **Highlights Synchronized to Main Report**: Updated Section 2 item `09` and Section 5 "Production read-only boundary and zero-residue audit (09)" status to `PASS` in `TEST_REPORT.md`.
