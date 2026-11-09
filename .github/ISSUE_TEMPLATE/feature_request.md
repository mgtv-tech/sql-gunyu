---
name: Feature Request
about: Suggest a new rule, dialect/version support, rewrite suggestion, cost model enhancement, or public API requirement
title: "[Feature]: "
labels: ["enhancement", "feature-request"]
assignees: []
---

## 1. Motivation & Context
<!-- What problem does this feature solve? Is there a typical slow query, antipattern, or architectural upgrade requirement? -->


## 2. Category
- [ ] **New Diagnostic Rule**: Identify new SQL antipatterns, implicit performance pitfalls, or risky operations
- [ ] **Index / Rewrite Suggestion**: Propose new index design strategies or equivalent SQL rewrite suggestions
- [ ] **Dialect / Version Support**: Support specific version execution plan nodes, system catalogs, or syntax
- [ ] **Cost / What-if Model**: More accurate access path selectivity, JOIN order cost, or operator overhead
- [ ] **API / Tooling Integration**: Result model export, CLI, configuration policy, or multilingual extensions
- [ ] **Other**

## 3. Target Database & Version Range
- [ ] MySQL (Target versions: e.g., 5.7 / 8.0 / 8.4)
- [ ] PostgreSQL (Target versions: e.g., 16 / 17)
- [ ] Cross-database general capability

## 4. Proposed Solution & Expected Behavior

### 4.1 Example SQL & Scenario
```sql

```

### 4.2 Expected Diagnostics or Suggestions
<!-- Expected Issue Code, severity level (CRITICAL/WARNING/INFO), suggestion details, or rewritten SQL -->
```text

```

## 5. SQL Semantics & Safety Considerations
> [!IMPORTANT]
> All optimization and rewrite suggestions in `sql-gunyu` must strictly preserve SQL semantic equivalence. They must not alter result sets, NULL three-valued logic, row counts, ordering, locking behavior, or DML impact scope.

- **Three-Valued Logic & NULL Impact**: <!-- Does this rewrite/rule involve boundary conditions such as NULL, NOT IN, or preserved rows in outer joins? -->
- **Implicit Type Conversion & Collation**: <!-- Does this rely heavily on specific column types, character sets, or collations? -->
- **Execution Safety**: <!-- Does this suggestion only produce static text / executable DDL scripts and never execute them automatically in production? -->

## 6. Alternatives Considered
<!-- Have other implementations been considered? Why choose this approach? -->

## 7. Additional Context
<!-- Relevant links to official documentation, execution plan comparisons, or academic/industry references -->
