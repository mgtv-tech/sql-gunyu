# SQL GunYu Technical Documentation

Welcome to the `sql-gunyu` documentation directory. This index provides structured navigation across core architecture specifications, public APIs, production safety guidelines, rule dictionaries, and developer references.

---

## Table of Contents

### 1. Core Architecture & Public API
- [🏛️ Architecture Whitepaper](architecture.md): System positioning, the four design pillars, end-to-end analysis pipeline, and cost model overview.
- [⚙️ Public API Specification & Lifecycle Reference](api.md): Core Go interfaces (`pkg/analysis.Agent`), adapter lifecycles, and serializable JSON contracts.
- [🔒 Production Security & Permission Boundaries](security_and_permissions.md): Read-only least privileges, execution boundaries, data privacy, and overload defense.
- [🧪 Testing Architecture & Safety Specification](testing.md): Layer-specific testing requirements, Golden file integrity, concurrency safety, and disposable database protocols.

### 2. Rule System & Policies (`rules/`)
- [📖 Rule System Overview & Profiles](rules/README.md): Rule categorization (AST, EXPLAIN, Metadata), severity levels, and built-in RuleSet filtering.
- [🐬 MySQL Rules Reference Manual (66 Sub-rules)](rules/mysql_rules.md): 10 rule families, 66 independently configurable sub-rules, Bad/Good SQL comparisons, and candidate index recommendations.
- [🐘 PostgreSQL Rules Reference Manual (193 Rules)](rules/postgresql_rules.md): 193 detection capabilities across PostgreSQL 16/17, advanced indexing (JSONB GIN, Trigram, Partial, Expression Indexes), and production DDL gates.
- [⚙️ Rule Policy & Configuration Guide](rules/configuration_guide.md): Numerical thresholds, blacklists, whitelists, severity overrides, and multilingual localization.

### 3. Developer & Contributor Guide (`developer_guide/`)
- [🧪 Database Fixture Capture Guide](developer_guide/fixture_capture_guide.md): Reproducible, safe procedures for capturing sanitized offline replay fixtures.
- [📝 How to Write & Contribute Rules](developer_guide/how_to_write_a_rule.md): End-to-end guide on creating, registering, testing, and localizing new audit rules.

### 4. Dialect Internal Designs & Test Evidence
- **MySQL Dialect**:
  - [MySQL Optimizer Architecture](mysql/mysql_optimizer_architecture.md)
  - [MySQL Cost Modeling & Statistical Sampling](mysql/sql_gunyu_mysql_cost_and_sampling.md)
  - [MySQL Optimizer Execution & Implementation](mysql/sql_gunyu_mysql_optimizer_implementation.md)
  - [MySQL Dialect Rule Status Tracking](mysql/mysql_sql_rules.md)
  - [MySQL Whole-Query Optimizer & Index Recommendation Refactor](changes/whole-query-optimizer-refactor/README.md)
- **PostgreSQL Dialect**:
  - [PostgreSQL Dialect Rule Status Tracking](postgresql/postgresql_sql_rules.md)
  - [PostgreSQL Goal 0: MySQL Baseline](postgresql/postgresql_mysql_baseline.md)
  - [PostgreSQL 16/17 Release Notes](postgresql/postgresql_release.md)
  - [PostgreSQL HypoPG what-if](api.md#hypopg--cost-space-isolation)
  - [PostgreSQL Testing Plan](postgresql/postgresql_test_plan.md)
  - [PostgreSQL vs MySQL Index Recommendation Comparison](postgresql/index_recommendation_comparison.md)

### 5. Release Notes & Quality Reports (`releases/`)
- [🚀 v0.4.0 Release Notes](releases/v0.4.0/README.md)
  - [🧪 v0.4.0 Release Test Report](releases/v0.4.0/TEST_REPORT.md)
