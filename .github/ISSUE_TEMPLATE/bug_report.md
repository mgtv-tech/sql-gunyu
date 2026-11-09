---
name: Bug Report
about: Report a defect in SQL auditing, parsing, EXPLAIN, rule diagnostics, index recommendations, or cost modeling
title: "[Bug]: "
labels: ["bug", "triage"]
assignees: []
---

## 1. Summary
<!-- A clear and concise description of the bug, or paste the specific error message / unexpected behavior -->


## 2. Environment
- **sql-gunyu Version / Commit Hash**: <!-- e.g., v0.4.0 or commit ffc8f14 -->
- **Go Version**: <!-- e.g., go version go1.22.5 darwin/arm64 -->
- **Target Database & Exact Version**: <!-- e.g., MySQL 8.0.36 / PostgreSQL 17.10 -->
- **Execution Mode**:
  - [ ] Offline static analysis (`AnalyzeStatic`)
  - [ ] Online connected analysis (`Analyze` / `Explain`)
- **CGO Enabled**:
  - [ ] Yes (`CGO_ENABLED=1`, required for PostgreSQL analysis)
  - [ ] No (`CGO_ENABLED=0`)
- **Operating System**: <!-- e.g., Ubuntu 22.04 / macOS Sonoma / Windows 11 -->

## 3. Minimal Reproducible Example

### 3.1 Schema DDL
<!-- Provide the minimal CREATE TABLE and CREATE INDEX statements required to reproduce the issue (must be sanitized/redacted!) -->
```sql

```

### 3.2 Query SQL
<!-- SQL statement that triggers the error, false positive, or false negative -->
```sql

```

### 3.3 Code Snippet
<!-- If triggered via Go code, provide a minimal reproducible snippet -->
```go

```

## 4. Expected vs Actual Output

### Expected Behavior
<!-- e.g., expected an INDEX_RANGE_SCAN warning, but none was reported; or expected composite index suggestion (a, b) -->

### Actual Output
<!-- The actual AnalyzeResult JSON, Issue code, error log, or panic trace returned -->
```json

```

## 5. Suspected Layer (Optional)
- [ ] `parser/binder` (SQL syntax parsing, AST nodes, aliases, column scoping)
- [ ] `explain` (Native execution plan parsing, plan node mapping)
- [ ] `metadata/db` (Schema metadata retrieval, statistics, sampling, caching)
- [ ] `optimizer/rules` (Static/dynamic rule matching, issue production, severity evaluation)
- [ ] `cost/what-if` (Selectivity estimation, access path selection, whole-query cost simulation)
- [ ] `analysis/api` (Public result structure, serialization, localization rendering)

## 6. Safety & Sanitization Confirmation
- [ ] **Sanitized**: The above SQL, DDL, logs, and configurations **do not contain** any real production credentials (username/password/DSN), private hostnames/IPs, confidential business data, or personally identifiable information (PII).
