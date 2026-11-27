# 01 - Offline Baseline Gate & Public Contract Test Report

> Return to main report: [TEST_REPORT.md](../TEST_REPORT.md)

## Basic Information

| Field | Content |
| --- | --- |
| Current Status | `PASS` |
| Execution Time | 2026-11-26 17:12–17:23 PST |
| Git Commit | `41838e6` (including tested workspace changes) |
| Go Version / OS / Arch | `go version go1.25.10 darwin/arm64` / Darwin arm64 |

## Test Objectives & Acceptance Criteria

- `go vet ./...`, `git diff --check`, `check-no-archive-go` all pass.
- Full offline unit tests `go test ./... -count=1` pass under conditions of zero network, zero DSN, and zero local environment variable dependencies, with **0 unexpected Skips**.
- Cross-dialect public contracts (`pkg/analysis`, `pkg/i18n`, `internal/testdbversion`) pass: v2 report JSON fields, 5-level severity, and Chinese/English and request-level language overrides are correct.
- MySQL asset and rule registration validation (`test-matrix-lint`, `test-mysql-fixture-lint`) and PG source coverage ledger validation pass.
- MySQL adapter compiles normally and passes offline unit tests under `CGO_ENABLED=0`.

## Standard Execution Commands

```bash
# 1. Fast offline comprehensive gate (includes vet, test-unit, test-common-contract, test-matrix-lint, test-fixtures, diff-check)
make ci-fast

# 2. Independently verify public contract, asset linting, and source coverage ledger
make test-common-contract
make test-matrix-lint
make test-mysql-fixture-lint
go test ./internal/postgresqltestworkload -run '^TestSourceCoverage' -count=1 -v

# 3. Verify MySQL pure Go (zero CGO) build and tests
CGO_ENABLED=0 go test ./pkg/analysis/... ./pkg/i18n/... ./pkg/mysql/... -count=1

# 4. Skip audit (confirm zero hidden skips offline)
go test -json ./... -count=1 | grep '"Action":"skip"' || true
```

## Execution Results Summary

| Check Item | Command | Status | Test Cases / Fail / Skip | Duration | Notes |
| --- | --- | --- | --- | --- | --- |
| Static Checks & Diff Validation | `make vet diff-check check-no-archive-go` | `PASS` | Exit code 0 | 3.11s | No code style, formatting, or unarchived file issues |
| Public Contract & i18n | `make test-common-contract` | `PASS` | 98 passed / 0 failed / 0 Skip | 0.86s | v2 structure, 5-level Severity, Chinese/English and request language overrides normal |
| Rule Registration & Asset Lint | `make test-matrix-lint` | `PASS` | 2 passed / 0 failed / 0 Skip | 4.10s | Rule registration matches asset ownership |
| MySQL Fixture Lint | `make test-mysql-fixture-lint` | `PASS` | 144 passed / 0 failed / 0 Skip | 10.11s | Loader and assertion validity checks passed |
| Fixed-Version Fixture Replay | `make test-fixtures` | `PASS` | MySQL 51 cases; PG 114 items passed / 0 / 0 | 7.11s | MySQL 8.0.45 (51 cases) + PG17 replay all passed |
| PG Source Coverage Ledger Validation | `go test ./internal/postgresqltestworkload -run '^TestSourceCoverage' -count=1 -v` | `PASS` | 21 passed / 0 failed / 0 Skip | 5.11s | `missing=0, unknown=0` |
| Pure Go (`CGO_ENABLED=0`) | `CGO_ENABLED=0 go test ./pkg/analysis/... ./pkg/i18n/... ./pkg/mysql/... -count=1` | `PASS` | 4223 passed / 0 failed / 0 Skip | 195.11s | Zero-CGO compilation and execution normal |
| Full Offline Gate (`ci-fast`) | `make ci-fast` | `PASS` | 10510 passed / 0 failed / 0 Skip | 441.50s | Exit code 0 |

## Detailed Evidence

- **Skip Audit Result**: Test case skip count is **0** (conforms to the 0-skip gate standard; run via `make -k ci-fast`, Go wrapper appends `-json` to tests to tally cases; packages without test files are not counted as skips).
- **Source Coverage Ledger Statistics**:
```text
source=1997 matched=1997 handled=1997 missing=0 unknown=0;
canonical/mysql_only=2, canonical/ported=49,
go_test/capability_gap=324, go_test/existing_pg=56, go_test/mysql_only=212,
go_test/out_of_scope=415, go_test/ported=456,
scenario/capability_gap=9, scenario/mysql_only=24, scenario/ported=450
```
- **Failures / Warnings**: None.

## Conclusion & Backfill Summary

- **Section Conclusion**: `PASS`
- **Highlights Synchronized to Main Report**: `make ci-fast` and all offline baseline gates, public contracts, asset linting, fixture replay, and pure Go (`CGO_ENABLED=0`) verifications passed; 0 Skips across all offline test cases.
