# 03 - MySQL Live Integration, Shadow & Index Calibration Test Report

> Return to main report: [TEST_REPORT.md](../TEST_REPORT.md)

## Basic Information

| Field | Content |
| --- | --- |
| Current Status | `PASS` |
| Test Date | 2026-11-26 |
| Git Commit | `41838e6` (including tested workspace changes) |
| Tested MySQL Version List | `mysql:8.0.45`, `mysql:5.7.44`, `mysql:8.4.13` |
| Toolchain / Host | `go1.25.10 darwin/arm64` (`Darwin 25.5.0 arm64`) |
| Target Environment Type | Local Docker temporary disposable containers (listening only on `127.0.0.1`, all destroyed via `docker rm -f` post-test) |

## Prerequisites & Authorization Confirmation

> **Mandatory Requirements**: This report involves database write operations such as creating tables, bulk inserting data, and creating/dropping indexes. Before execution, confirm:
> - [x] Explicit user authorization has been obtained;
> - [x] `SQL_GUNYU_MYSQL_TEST_DSN`, `SQL_GUNYU_MYSQL_SHADOW_DSN`, and `SQL_GUNYU_MYSQL_QUALIFICATION_DSN` all point to disposable local loopback (`127.0.0.1`) Docker container test schemas;
> - [x] Reports and logs never record real DSNs, passwords, hostnames, or production sample rows; containers destroyed post-test, sanitized evidence saved in local temporary directories.

## Test Objectives & Acceptance Criteria

- Connectivity audit Smoke (`test-mysql-smoke`) and audit/cost integration matrix (`test-mysql-matrix`) pass.
- Shadow MySQL invisible index backend validation (`test-shadow`) passes.
- Index design qualification (`test-mysql-qualification`) passes: native `EXPLAIN` plans before and after actual index creation, cost directionality, NULL-aware result set semantic checksums, ABBA live testing and replay all pass, with successful cleanup of test objects.
- Live Planbench (`test-mysql-planbench-live`) and Live Index Replay (`test-mysql-liveix`) pass.
- Multi-version live tests (`5.7.44` / `8.0.45` / `8.4.13`) record results per version.

## Standard Execution Commands

```bash
# 1. MySQL 8.0.45 (temporary container on 127.0.0.1 random port, fresh pre-built test_gunyu / test_gunyu_shadow / sql_gunyu_phase3d_test)
export SQL_GUNYU_MYSQL_LIVE_VERSION='8.0.45'
export SQL_GUNYU_PHASE3D_MUTATE=1
make test-mysql-live

# 2. MySQL 5.7.44 (127.0.0.1 random port) and MySQL 8.4.13 (127.0.0.1 random port)
make mysql-init
make test-mysql-smoke
make test-mysql-matrix
```

## Execution Results Summary

| MySQL Version | Sub-suite | Status | Test Cases / Fail / Skip | Duration | Key Metrics / Notes |
| --- | --- | --- | --- | --- | --- |
| `8.0.45` | `make test-mysql-live` (Overall entrypoint) | `PASS` | 7 sub-stages passed | — | Aggregated based on individual sub-stage final results |
| `8.0.45` | └ `mysql-init` | `PASS` | - | - | Initialized `test_gunyu` successfully |
| `8.0.45` | └ `test-mysql-smoke` | `PASS` | 1 / 0 / 0 | `1.22s` | Live DB connection and audit passed |
| `8.0.45` | └ `test-mysql-matrix` | `PASS` | 1252 / 0 / 0 | `260.83s` | Both tests/mysql and pkg/mysql/cost passed; duration is sum of package times |
| `8.0.45` | └ `test-shadow` | `PASS` | 1 / 0 / 0 | `0.34s` | Invisible index verification passed |
| `8.0.45` | └ `test-mysql-qualification` (Live & recorded replay) | `PASS` | Live passed, 0 Skip; replay 14 / 0 / 0 | — | Live qualification verification passed |
| `8.0.45` | └ `test-mysql-planbench-live` | `PASS` | 51 cases / 0 failed / 0 Skip | — | 44 PASS / 7 CHECK / 0 FAIL |
| `8.0.45` | └ `test-mysql-liveix` | `PASS` | 1 / 0 / 0 | `480.42s` | Completed 18 live index cases; observed 1 missed recommendation in `P12-B`. Residual temporary schemas: 0 |
| `8.4.13` | `mysql-init` / `smoke` / `matrix` | `PASS` | 1251 / 0 / 1 | `53.78s` | Matrix statistics; Smoke passed independently. Only dedicated test without Shadow configured skipped. |
| `5.7.44` | `mysql-init` / `smoke` / `tests/mysql` | `PASS` | 29 / 0 / 0 | `3.92s` | Matrix statistics; Smoke passed independently. 5.7 CTE static fallback passed. |
| `5.7.44` | `pkg/mysql/cost` | `PASS` | 1222 / 0 / 1 | `49.69s` | Matrix statistics; Smoke passed independently. Only dedicated test without Shadow configured skipped. |

## Cleanup & Skip Details

- **Cleanup & Zero Residue Confirmation**:
  - Post-test `SHOW DATABASES` confirmed zero residual `sgy_ixlab_*` schemas on `8.0.45`, `5.7.44`, and `8.4.13`;
  - All temporary Docker containers destroyed, zero residue confirmed via `docker ps`.
- **Skip Details**:
  - `8.0.45`: 0 Skip.
  - `5.7.44`, `8.4.13`: 1 whitelisted Skip each (`TestShadowMySQLBackendWithRealInvisibleIndex`, due to absence of dedicated `SQL_GUNYU_MYSQL_SHADOW_DSN` for 5.7/8.4).

## Conclusion

**PASS**.
