# 10 - Docker Demo End-to-End Smoke & Documentation Consistency Test Report

> Return to main report: [TEST_REPORT.md](../TEST_REPORT.md)

## Basic Information

| Field | Content |
| --- | --- |
| Current Status | `PASS` |
| Execution Time | 2026-11-26 17:14–18:12 PST |
| Git Commit | `41838e6` (including tested workspace changes) |
| Docker Version / Image Tag | Client & Server both `24.0.2`, Docker Desktop, Image `sql-gunyu-demo:rerun-h1uxcy` (`linux/arm64`) |
| Container MySQL Version | `8.4.10` |
| Go Toolchain | Local `go1.25.10 darwin/arm64`, container build phase `go1.22.12` |

## Test Objectives & Acceptance Criteria

- All unit tests in `examples/docker_mysql` (`web_test.go`) pass.
- Docker image builds successfully on the first attempt from current code.
- `./examples/docker_mysql/smoke.sh` passes end-to-end:
  - Container becomes ready within a 512MB memory limit, recording cold-start duration and idle memory;
  - Homepage contains expected sample table row counts, DDL statements, and preset SQL switching controls;
  - Chinese and English `/analyze` requests return `COMPLETED`, containing expected static warnings (e.g., `WHERE_OP_ON_COLUMN`, `SELECT_STAR`), native `EXPLAIN` plans, composite index suggestions, and `MODEL_COST` relative reduction evaluations;
  - Container and volumes clean up automatically upon exit.
- Public documentation aligns with actual code and contracts:
  - `README.md` / `README.zh-CN.md` (supported versions, installation, and quick start examples);
  - `docs/api.md` / `docs/zh-CN/api.md` / `docs/openapi.yaml`;
  - `docs/rules/mysql_rules.md` / `docs/zh-CN/rules/mysql_rules.md` / `docs/rules/configuration_guide.md`.

## Standard Execution Commands

```bash
# 1. Docker Demo Go unit tests
go test ./examples/docker_mysql/... -count=1

# 2. Build Demo image
docker build -f examples/docker_mysql/Dockerfile -t sql-gunyu-demo:rerun-h1uxcy .

# 3. Execute end-to-end smoke script
./examples/docker_mysql/smoke.sh sql-gunyu-demo:rerun-h1uxcy
```

## Execution Results Summary

| Check Item | Command / Method | Status | Key Metrics / Notes |
| --- | --- | --- | --- |
| Demo Web Unit Tests | `go test ./examples/docker_mysql/... -count=1 -v`; verified via `-json` | `PASS` | 6 top-level tests, 38 subtests passed, 0 failures, 0 Skips |
| Docker Image Build | `docker build -f examples/docker_mysql/Dockerfile -t sql-gunyu-demo:rerun-h1uxcy .` | `PASS` | Build succeeded in 25.210s, hitting local BuildKit cache. Image size: 839,717,924 B (~840 MB) |
| Container End-to-End Smoke | `./examples/docker_mysql/smoke.sh sql-gunyu-demo:rerun-h1uxcy` | `PASS` | 512 MiB limit, ready in 24s, idle memory 213.1 MiB, exit code 0, container and anonymous volumes cleaned up |
| README / API / OpenAPI Consistency | Extract README examples and compile/run, check Go signatures, OpenAPI, and measured responses | `PASS` | All 8 examples across Chinese and English READMEs compiled, 4 offline examples ran successfully. Signatures, response models, and Demo JSON required fields verified across 6 public endpoints |
| Rule & Configuration Doc Consistency | Compile `DefaultRuleCatalog()`, `DefaultRulePolicy()`, live reports, and configuration examples | `PASS` | 66 registered rule names matched across English and Chinese manuals; Demo's 3 diagnostic levels matched. Configuration guide examples compiled, 34 parameter table default values matched |

## Detailed Evidence & Anomaly Analysis

- Image ID is `sha256:c28011ef11ae38f322201eb76d2b77071724981b321cdcf6ab5cb764870e0f46`. Measured cold-start reflects fresh container initializing the sample database for the first time. The script did not return optional cgroup peak metrics.
- Homepage verified four sample table row counts (5,000 / 2,000 / 120,000 / 180,000), DDL statements, and preset switching controls.
- Default SQL in both English and Chinese returned `COMPLETED`, triggering `SELECT_STAR` and `WHERE_OP_ON_COLUMN`, and recommending composite index `(tenant_id, status, created_at)`. `MODEL_COST` was `COMPARABLE`, dropping from 13,830.92 to 75.36, a relative model reduction of 99.46%. Native EXPLAIN for `orders` returned `ALL`, `Using where; Using filesort`, estimating 119,942 scanned rows.
- Primary key point lookup used `PRIMARY` with no index recommended. That response was `PARTIAL`, with the `COST` stage as `SKIPPED / COST_NOT_EVALUABLE`, matching the assertion scope in the smoke script. Three-table JOIN returned `COMPLETED`, containing three native plan rows.
- During smoke testing, the original script was wrapped solely to capture container ID, volume ID, and HTTP responses. Post-exit checks of Docker container and volume lists confirmed both created objects were removed.
- **Smoke Script Key Output**:

```text
Fresh container ready in 24 seconds
Idle memory: 213.1MiB / 512MiB
Smoke exit: 0
```

### Documentation Cross-Check Results

1. Across the two dialects in [OpenAPI](../../../openapi.yaml), all 6 endpoints map directly to Go signatures: `Analyze` / `AnalyzeStatic` reference `AnalysisReport`, while `Explain` references `AnalysisExplainResult`. All 177 local schema references resolve properly. Four live Demo responses were cross-checked field by field against declarations; required fields, types, and enums all matched.
2. [English API](../../../api.md), Chinese API, and English/Chinese READMEs limit static auditing strictly to facts provable from the AST. Code snippet module paths match `go.mod`, and static quick-start examples produce expected diagnostics in both languages.
3. Both the [English Rule Manual](../../../rules/mysql_rules.md) and [Chinese Rule Manual](../../../zh-CN/rules/mysql_rules.md) contain 66 registered rule names each. In actual runs, `SELECT_STAR` and `WHERE_OP_ON_COLUMN` triggered `NOTICE`, and `orders` `FULL_TABLE_SCAN` triggered `ERROR`, aligning with manual trigger conditions.
4. Combined MySQL and PostgreSQL snippets in the [Configuration Guide](../../../rules/configuration_guide.md) compiled cleanly. All 34 default values across the two parameter tables matched runtime policies.

All 8 targeted tests and 4 version tests for public JSON, OpenAPI, rule catalogs, and PostgreSQL release documentation passed with 0 Skips. Raw logs for this run are located at `/private/tmp/sg-release.h1UXCy/`.

## Conclusion & Backfill Summary

- **Section Conclusion**: `PASS`. Demo unit tests, image build, container smoke, and public documentation consistency in the workspace all passed.
- **Synchronized to Main Report**: Gate statuses, Demo metrics, documentation comparisons, Skips, and unexecuted items. This cycle strictly recorded test findings; no changes were made to source code, Golden files, fixtures, thresholds, timeouts, or Skip configurations.
- **Verification Scope**: Demo evaluated against in-container MySQL 8.4.10; README live database example was compiled only. Remote installation, other architectures, and cacheless image rebuilds were not executed.
