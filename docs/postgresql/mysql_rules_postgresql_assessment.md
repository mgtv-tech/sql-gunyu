# MySQL Rules PostgreSQL Assessment


This document tracks the correspondence between legacy MySQL default rules and PostgreSQL detection capabilities in `pkg/postgresql`. The source of truth for PostgreSQL rules remains `docs/postgresql/postgresql_sql_rules.md`.

## Implementation Status

Criteria:
- `Completed`: Current implementation, registry, and tests cover the core diagnostic semantics of the legacy rule.
- `Partial`: An approximate rule or recommendation exists, but scope or metadata evidence is incomplete.
- `Unimplemented`: No public rule currently satisfies the legacy requirement.
- `Not Migrated`: Evaluated as not applicable or anti-pattern for PostgreSQL.

### Status Summary (55 Proposed Rules)

| Status | Count | Description |
|---|---:|---|
| Completed | 55 | Direct rule or PostgreSQL equivalent capability in place |
| Partial | 0 | Core semantics delivered; conservative fallback when evidence is lacking |
| Unimplemented | 0 | All target public rules delivered |
| Total | 55 | Evaluated rules |

### MySQL to PostgreSQL Rule Mapping

| MySQL Rule | Status | PostgreSQL Equivalent / Capability |
|---|---|---|
| `sql_style.select_star` | Completed | `PG.SELECT_STAR` |
| `sql_style.limit_no_order_by` | Completed | `PG.LIMIT_WITHOUT_ORDER` |
| `sql_style.sql_length` | Completed | `PG.SQL_TOO_LONG` |
| `sql_style.where_in_too_many` | Completed | `PG.IN_LIST_TOO_LARGE` |
| `sql_style.where_in_no_where` | Completed | `PG.IN_SUBQUERY_WITHOUT_WHERE` |
| `sql_style.limit_exceed` | Completed | `PG.LIMIT_EXCEEDS` |
| `sql_style.limit_no_use_offset` | Completed | `PG.OFFSET_PAGINATION` |
| `sql_style.limit_offset_exceed` | Completed | `PG.LARGE_OFFSET` |
| `sql_style.forbid_func` | Completed | `PG.FORBIDDEN_FUNCTION` |
| `sql_style.value_string_space` | Completed | `PG.STRING_LITERAL_PADDING` |
| `dml.insert_require_columns` | Completed | `PG.INSERT_WITHOUT_COLUMNS` |
| `dml.insert_autoincrement` | Completed | `PG.IDENTITY_COLUMN_EXPLICIT_VALUE` |
| `dml.lock_update` | Completed | `PG.ROW_LOCKING` |
| `dml.update_delete_no_where` | Completed | `PG.DML_WITHOUT_WHERE` |
| `groupby_orderby.groupby_too_many_item` | Completed | `PG.GROUP_BY_TOO_MANY` |
| `groupby_orderby.groupby_op_on_item` | Completed | `PG.GROUP_BY_EXPRESSION` |
| `groupby_orderby.groupby_diff_table` | Completed | `PG.GROUP_BY_DIFFERENT_RELATIONS` |
| `groupby_orderby.groupby_const_or_ordinal` | Completed | `PG.GROUP_BY_CONSTANT_OR_ORDINAL` |
| `groupby_orderby.groupby_no_order_by` | Completed | `PG.GROUP_BY_WITHOUT_ORDER` |
| `groupby_orderby.orderby_too_many_item` | Completed | `PG.ORDER_BY_TOO_MANY` |
| `where.no_index` | Completed | `PG.UNINDEXED_PREDICATE` & `PG.INDEX_RECOMMENDATION` |
| `where.leading_wildcard` | Completed | `PG.LEADING_WILDCARD_LIKE` |
| `join.no_index` | Completed | `PG.JOIN_UNINDEXED_LOOKUP` |
| `join.too_many_tables` | Completed | `PG.TOO_MANY_JOINS` |
