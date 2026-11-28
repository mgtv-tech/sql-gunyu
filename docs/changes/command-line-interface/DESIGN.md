---
title: Command-Line Tool (CLI) - Design & Contract Specification
status: Implemented; Acceptance Verified
last_verified: 2026-11-28
---

# sql-gunyu Command-Line Tool (CLI): Design & Contract Specification

**English** | [简体中文](../../../zh-CN/changes/command-line-interface/DESIGN.md)

**Status: Implemented; Acceptance Verified.** This document defines the target user experience, command contract, report schemas, and release acceptance criteria for the `sql-gunyu` command-line tool.

## 1. User Tasks & Product Boundaries

| User Task | Command | Success Outcome |
|---|---|---|
| Developers check SQL files before commit; CI enforces gate pass/block based on severity | `sql-gunyu lint` | Static findings, source file line numbers, and batch exit codes for each SQL statement. Runs offline without database access or credentials. |
| DBAs investigate a batch of slow queries, identifying high-priority issues and supporting evidence | `sql-gunyu analyze` | Analyzes statements against a live target database, presenting static findings, native execution plans, and engine-supported recommendations with quantified benefits and limitations. |

The CLI natively supports both MySQL and PostgreSQL. Each invocation processes **one input, one dialect, and one report**. HTML reports provide immediate human readability, while JSON reports are designed for automated consumption by CI pipelines and monitoring platforms. The scope is strictly bounded to batch processing of independent SQL statements; interactive REPLs, script execution, directory traversal, cross-statement transaction modeling, and automated application of recommendations are out of scope.

## 2. Commands & Parameters

```bash
# Local audit: generates a standalone, offline-viewable HTML report based on extension
sql-gunyu lint --dialect mysql --in queries.sql --out audit.html

# CI reading SQL from stdin: blocks execution on WARNING or higher severity
sql-gunyu lint --dialect postgresql --in - --out audit.json --fail-on WARNING < queries.sql

# Connected analysis: reads connection configuration from SQL_GUNYU_MYSQL_DSN by default
sql-gunyu analyze --dialect mysql --in slow.sql --out slow.html --lang zh

# Custom environment variable: teams with custom secret variable names specify it directly
sql-gunyu analyze --dialect postgresql --dsn-env REVIEW_PG_DSN --in slow.sql --out slow.json

# Explicit DSN: passes expanded value (visible in process argument listings on some OSes)
sql-gunyu analyze --dialect mysql --dsn "$REVIEW_MYSQL_DSN" --in slow.sql --out slow.html
```

| Parameter | Mode | Values, Defaults, and Behavior |
|---|---|---|
| `--dialect` | Both | Required. Must be `mysql` or `postgresql`. An input file is parsed strictly according to the specified dialect. |
| `--in` | Both | Required. A UTF-8 SQL file path, or `-` for stdin. Supports UTF-8 BOM, LF, and CRLF line endings. |
| `--out` | Both | Required. Path for the generated report. Parent directory must exist; refuses when pointing to the same file as `--in`. |
| `--format` | Both | `html` or `json`. Inferred from `.html` or `.json` extensions when omitted; defaults to HTML if extension is absent. Other extensions require explicit specification; conflicts with known extensions cause errors. |
| `--fail-on` | Both | Default `ERROR`. Allowed values: `INFO`, `NOTICE`, `WARNING`, `ERROR`, `CRITICAL`, `none`. Inclusive lower bound on severity; `none` disables finding-triggered gate blocking. |
| `--lang` | Both | `en` or `zh`, default `en`. Affects UI labels and diagnostic descriptions; JSON keys, diagnostic codes, severity strings, and exit codes remain fixed. |
| `--dsn-env` | analyze | Specifies the environment variable to read. Defaults to `SQL_GUNYU_MYSQL_DSN` for MySQL and `SQL_GUNYU_POSTGRES_DSN` for PostgreSQL. |
| `--dsn` | analyze | Explicit driver DSN, overriding default environment variables. Mutually exclusive with explicit `--dsn-env`. Empty or malformed explicit values fail immediately without falling back. |
| `--timeout` | analyze | Default `15s`. Accepts positive Go durations (e.g. `500ms`, `1m`). Initial connection and each statement evaluation receive independent deadlines. |
| `--help`, `--version` | Top-level | `--version` prints CLI version; subcommands support their own `--help`. Help and version exit normally without requiring input files or DSNs. |

`lint` ignores DSN environment variables and reports a usage error if connection-specific flags are passed. Scripts should prefer environment variables for credentials. In all modes, the CLI suppresses passwords, DSNs, and credentials from output and error streams.

## 3. Batch Statement Analysis Mechanics

1. **Boundary Recognition.** Identifies top-level semicolons according to dialect rules, preserving quoted identifiers, string literals, comments, and PostgreSQL dollar-quoted blocks. The final statement may omit a trailing semicolon. Whitespace, empty statements, and standalone comments are skipped; MySQL executable comments are processed according to dialect semantics rather than discarded.
2. **Source Attribution.** Statement numbering and 1-based start/end line numbers span from the first token to the closing token or semicolon. Original line breaks are preserved. Multiple statements on the same line are disambiguated by statement index. When only coarse statement boundaries are known, the UI explicitly labels it as "statement start line".
3. **Sequential Execution.** Statements are evaluated sequentially in input order, reusing a single `Agent` instance across the batch. `lint` invokes `AnalyzeStatic` per statement; `analyze` invokes `Analyze` per statement and extracts native execution plans from the unified report. The latter performs only read-only metadata queries, statistics retrieval, and read-only `EXPLAIN`; it never executes input SQL, `EXPLAIN ANALYZE`, or recommended DDL. PostgreSQL preserves the default configuration disabling HypoPG.
4. **Target Context Invariance.** Statements within a file are treated as independent requests. Session-altering directives that affect subsequent execution contexts (such as `USE`, `SET search_path`, `DELIMITER`, or psql meta-commands) halt remaining batch processing and record the location, preventing subsequent queries from being analyzed against incorrect catalogs or boundaries. Unrecognized but reliably delimited statements are recorded as failures while allowing subsequent statements to proceed. Applicability is governed by the single-statement capabilities of the respective Agent.
5. **Atomic Report Delivery.** All available results are preserved in their original sequence. Both complete and partial runs produce viewable reports. Output is staged to a temporary file in the destination directory and atomically renamed upon successful completion, preserving existing files if an error occurs. Summaries and fatal errors are emitted to stderr, detailing the output path or failure cause.

## 4. Report Formats

### HTML: Visual Inspection & Evidence Provenance

The report header summarizes execution mode, dialect, source file, completion status, issue counts, and the gate threshold. Statements are listed in input order by default, with filtering options for "Threshold Met" and "Incomplete". Expanding a statement reveals original SQL text, diagnostics, native execution plans, recommended actions, benefit calculations, and engine limitations. The report is delivered as a self-contained single file viewable offline. SQL, identifiers, and error strings are strictly escaped as text.

**Connected Report Excerpt** (illustrative mockup for layout evaluation):

```text
slow.sql  ·  MySQL  ·  Connected Analysis               Audit Incomplete
2 Recognized  |  1 Completed  |  1 Partial  |  0 Failed  |  1 Finding at or above ERROR

#   Lines    Status     Highest   Summary
1   1–3      Completed  ERROR     FULL_TABLE_SCAN
2   5–6      Partial    —         Missing permissions to read view plan

▾ #1  SELECT id FROM orders WHERE tenant_id = 7 ORDER BY created_at DESC LIMIT 20;
  Native EXPLAIN   orders · ALL · Estimated rows examined: 12,000
  Action           Evaluate composite index orders(tenant_id, created_at)
  Benefit Basis    MySQL internal model, query cost reduced from 100 to 30 (~70% reduction)
  Measured Latency Not measured

▾ #2  Static audit completed. Native EXPLAIN unavailable; permission details preserved in stage diagnostics.
```

Native execution plans, internal model estimates, and measured latencies are distinguished by separate badges. Percentages are displayed only when comparable baseline and candidate metrics exist; composite index benefits are attributed to the complete action set. Advisory-only recommendations explain their rationale, and actionable DDL is displayed only when marked `AVAILABLE` with concrete SQL.

### JSON: Automated Consumption for CI/CD

JSON reports use the structured version identifier `sql-gunyu-cli/v1`, capturing metadata, gate status, statement outcomes, and evidence:

```json
{
  "schema_version": "sql-gunyu-cli/v1",
  "mode": "lint",
  "dialect": "mysql",
  "input": "queries.sql",
  "fail_on": "ERROR",
  "summary": {
    "status": "COMPLETED",
    "gate": "BLOCKED",
    "recognized": 1,
    "completed": 1,
    "partial": 0,
    "failed": 0,
    "issues": 1,
    "blocking_issues": 1
  },
  "statements": [
    {
      "number": 1,
      "start_line": 1,
      "end_line": 1,
      "status": "COMPLETED",
      "issues": [
        {
          "code": "WHERE_COMPARE_NULL",
          "severity": "CRITICAL",
          "message": "NULL comparison with = or != always returns NULL, use IS NULL or IS NOT NULL instead."
        }
      ],
      "errors": []
    }
  ],
  "errors": []
}
```

- `recognized` represents the number of bounded statements included in the evaluation, satisfying `recognized = completed + partial + failed`. Trailing text that cannot be cleanly delimited is recorded in batch-level `errors` with its start line.
- `issues` and `blocking_issues` track findings across statements, including partial results. Statement and batch `errors` record stable `code` identifiers, localized `message` strings, and associated `stage` or `start_line` information.
- Connected statements may include `stages`, `explain`, and `recommendations`, projecting SDK execution stages, native plan structures, and candidate designs. Missing native plans omit `explain` and record the underlying cause in stage diagnostics.
- HTML reports embed original source SQL. JSON reports omit redundant source SQL text by default; however, rule evidence, native plans, and diagnostics may contain business identifiers and literals. Both report formats must be treated as sensitive data.

## 5. Error Handling & Exit Codes

**Evaluation completeness takes precedence over gate blocking.** Statement results reconcile SDK error returns, execution stage status, and report availability. Non-nil errors preserve partial reports and mark the statement incomplete. Completed audits may validly produce zero recommendations.

| Exit Code | Report Verdict | Meaning |
|---|---|---|
| `0` | `COMPLETED / PASSED` | Execution completed without errors and zero findings reached `--fail-on`, or `--fail-on none` was selected for a completed run. |
| `1` | `COMPLETED / BLOCKED` | Execution completed without fatal errors, but at least one finding met or exceeded `--fail-on`. Reports are delivered normally. |
| `2` | `INCOMPLETE / INDETERMINATE` | Configuration, argument, execution, or delivery failure. Exit code 2 takes precedence over findings or `--fail-on none`. |

| Condition | Handling & Delivery |
|---|---|
| Invalid flags, conflicting sources, missing DSN, unreadable input, invalid output path | Fails prior to analysis, reporting the cause to stderr. No report is written; existing files remain untouched. |
| Connection authentication failure or initial deadline exceeded | Halts prior to statement processing; stderr advises checking dialect, credentials, or network. Credentials are suppressed. |
| Empty input file, comments-only, or whitespace-only | Generates incomplete report with `recognized = 0` and batch error `EMPTY_INPUT`. |
| Single statement syntax error with reliable subsequent boundary | Marks statement `FAILED`, records line and cause, and proceeds to subsequent statements. |
| Read interruption, unclosed quotes, encoding errors, or session-altering directives | Saves completed statement results, records batch error, and marks unhandled trailing lines. |
| Single statement permission error or statement timeout | Marked `PARTIAL` if findings exist or `FAILED` otherwise; stage details are preserved and subsequent statements continue. |
| User cancellation (Ctrl-C / SIGINT) | Cancels pending database requests, preserves processed statements with status `CANCELLED`, and exits with code 2. |
| Report write, flush, or atomic rename failure | Returns exit code 2, details failure to stderr, cleans up temporary files, and leaves existing target files intact. |

## 6. Release Acceptance Criteria

The following acceptance criteria govern release qualification; live database tests run strictly against disposable loopback test instances:

| ID | Scenario | Acceptance Condition |
|---|---|---|
| A1 | Offline `lint` for both dialects with invalid DSNs in the environment | Both dialects complete successfully. Diagnostic codes and severities match direct SDK invocations; zero network connections attempted. |
| A2 | Validation of default env, `--dsn-env`, `--dsn`, conflicts, and empty values for both dialects | Connects to intended targets; conflicts or empty explicit DSNs return exit code 2. Dummy credentials never leak into stdout, stderr, HTML, or JSON. |
| A3 | Mixed single-line multiple statements, multi-line SQL, comments, quoted semicolons, PG dollar quoting, BOM/CRLF, and omitted final semicolons | Statement counts, ordering, and line spans match ground truth; trailing syntax anomalies are marked accurately, and valid statements remain readable. |
| A4 | Identical inputs tested against findings below, equal to, and above `--fail-on`, plus `--fail-on none` | Summary aggregations match detail rows, returning exit codes 0 or 1 as expected; mixed parse failures consistently yield exit code 2. |
| A5 | Authorized connected runs for both dialects, followed by revoking permissions on individual objects | Successful cases map native execution plans; partial permission failures preserve completed stages and allow subsequent queries to finish; unquantified recommendations omit benefit metrics. |
| A6 | Supported DML analyzed via `analyze`, including files containing session directives | Database schema, rows, and indexes remain unchanged; zero input DML, recommended DDL, or `EXPLAIN ANALYZE` executed; text after session directives is marked unhandled. |
| A7 | Frozen statement results rendered to HTML and JSON in English and Chinese | States, counts, ordering, and diagnostic codes align across formats; JSON parses cleanly, and HTML opens offline with proper escaping of special characters. |
| A8 | Injected statement timeouts, cancellations, identical `--in`/`--out` paths, and rename failures | Error stages and exit codes conform to the exception specification. Input files and existing reports are not truncated; atomically replaced files are fully readable. |
| A9 | Verification of downloaded release binaries across all supported targets | Linux and macOS binaries on `amd64` and `arm64` execute offline dialect samples without requiring Go or C compilers. Releases state compatibility, and README provides local and CI reproduction steps. |

**Default Configurations:**
- Each invocation processes one input file and emits one report;
- HTML is the default report presentation format;
- Both modes default to `--fail-on ERROR`;
- Connected mode allocates a 15-second deadline per statement;
- Successful report generation atomically replaces existing target files.
