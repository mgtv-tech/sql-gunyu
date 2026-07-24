package mysql_test

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
)

func runMySQLAuditIndexWhereCases(t *testing.T, env *mysqlAuditIntegrationEnv) {
	// 普通索引（等值查询）
	t.Run("city_equality_should_suggest_create_index", func(t *testing.T) {
		c := auditCase{
			Name: "city equality should suggest create index",
			SQL:  "SELECT id, name FROM users WHERE city = 'city_0001'",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueType("FULL_TABLE_SCAN"),
				Suggestions: []*optimizer.Suggestion{{
					Actions: []*optimizer.SugAction{{
						Type: optimizer.SugCreateIndex,
						SQL:  "CREATE INDEX idx_users_city_name ON users (city, name)",
					}},
				}},
			}},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 复合索引（最左前缀命中）
	t.Run("composite_index_leftmost_hit_should_avoid_full_table_scan", func(t *testing.T) {
		c := auditCase{
			Name: "composite index leftmost hit should avoid full table scan",
			BeforeSQL: []string{
				"CREATE INDEX idx_rt_users_city_age_hit ON users (city, age)",
			},
			AfterSQL: []string{
				"DROP INDEX idx_rt_users_city_age_hit ON users",
			},
			TouchedTables: []string{"users"},
			SQL:           "SELECT id FROM users WHERE city = 'city_0001' AND age = 20",
			ForbidIssue:   []string{"FULL_TABLE_SCAN"},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 复合索引（最左前缀未命中）
	t.Run("composite_index_leftmost_miss_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "composite index leftmost miss should be reported",
			BeforeSQL: []string{
				"CREATE INDEX idx_rt_users_city_age_miss ON users (city, age)",
			},
			AfterSQL: []string{
				"DROP INDEX idx_rt_users_city_age_miss ON users",
			},
			TouchedTables: []string{"users"},
			SQL:           "SELECT id FROM users WHERE age = 20",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueWhereCombineIndexLeft},
				{Type: optimizer.IssueOptIndexScan,
					Suggestions: []*optimizer.Suggestion{{
						Actions: []*optimizer.SugAction{{
							Type: optimizer.SugCreateIndex,
							SQL:  "CREATE INDEX idx_users_age ON users (age)",
						}},
					}},
				},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 覆盖索引（避免回表）
	t.Run("covering_index_should_avoid_full_table_scan", func(t *testing.T) {
		c := auditCase{
			Name: "covering index should avoid full table scan",
			BeforeSQL: []string{
				"CREATE INDEX idx_rt_users_city_age_id_cover ON users (city, age, id)",
			},
			AfterSQL: []string{
				"DROP INDEX idx_rt_users_city_age_id_cover ON users",
			},
			TouchedTables: []string{"users"},
			SQL:           "SELECT id, city, age FROM users WHERE city = 'city_0001' AND age = 20",
			ForbidIssue:   []string{"FULL_TABLE_SCAN"},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 覆盖索引缺失
	t.Run("missing_covering_index_should_be_full_table_scan", func(t *testing.T) {
		c := auditCase{
			Name: "missing covering index should be full table scan",
			SQL:  "SELECT id, city, age FROM users WHERE city = 'city_0001' AND age = 20",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueFullTableScan,
				Suggestions: []*optimizer.Suggestion{{
					Actions: []*optimizer.SugAction{{
						Type: optimizer.SugCreateIndex,
						SQL:  "CREATE INDEX idx_users_city_age ON users (city, age)",
					}},
				}},
			}},
		}
		runMySQLAuditCase(t, env, c)
	})

	// WHERE 中 OR：同表同列可索引
	t.Run("where_or_same_column_should_avoid_full_table_scan_with_index", func(t *testing.T) {
		c := auditCase{
			Name: "where or same column should avoid full table scan with index",
			BeforeSQL: []string{
				"CREATE INDEX idx_rt_users_age_or_same ON users (age)",
			},
			AfterSQL: []string{
				"DROP INDEX idx_rt_users_age_or_same ON users",
			},
			TouchedTables: []string{"users"},
			SQL:           "SELECT id FROM users WHERE age = 20 OR age = 21",
			ForbidIssue:   []string{"FULL_TABLE_SCAN"},
		}
		runMySQLAuditCase(t, env, c)
	})

	// WHERE 中 OR：同表跨列导致索引失效
	t.Run("where_or_cross_columns_should_report_full_table_scan", func(t *testing.T) {
		c := auditCase{
			Name: "where or cross columns should report full table scan",
			BeforeSQL: []string{
				"CREATE INDEX idx_rt_users_age_or_cross ON users (age)",
			},
			AfterSQL: []string{
				"DROP INDEX idx_rt_users_age_or_cross ON users",
			},
			TouchedTables: []string{"users"},
			SQL:           "SELECT id FROM users WHERE age = 20 OR city = 'city_0001'",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueFullTableScan,
				Suggestions: []*optimizer.Suggestion{{
					Actions: []*optimizer.SugAction{{
						Type: optimizer.SugCreateIndex,
						SQL:  "CREATE INDEX idx_users_city_age ON users (city, age)",
					}},
				}},
			}},
		}
		runMySQLAuditCase(t, env, c)
	})

	//
	t.Run("where_or_cross_columns_should_report_full_table_scan", func(t *testing.T) {
		c := auditCase{
			Name: "where or cross columns should report full table scan",
			SQL:  "SELECT id FROM users WHERE age = 20 OR city = 'city_0001'",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueFullTableScan,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{{
								Type: optimizer.SugCreateIndex,
								SQL:  "CREATE INDEX idx_users_city ON users (city)",
							}},
						},
						{
							Actions: []*optimizer.SugAction{{
								Type: optimizer.SugCreateIndex,
								SQL:  "CREATE INDEX idx_users_age ON users (age)",
							}},
						},
					},
				},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// WHERE 中 OR + AND + 表达式（函数/运算）导致索引失效
	t.Run("where_or_and_expression_on_indexed_column_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "where or and expression on indexed column should be reported",
			BeforeSQL: []string{
				"CREATE INDEX idx_rt_users_created_at_or_and ON users (created_at)",
			},
			AfterSQL: []string{
				"DROP INDEX idx_rt_users_created_at_or_and ON users",
			},
			TouchedTables: []string{"users"},
			SQL:           "SELECT id FROM users WHERE (age = 20 OR age = 21) AND YEAR(created_at) = 2024",
			ExpectIssue: []*optimizer.Issue{
				{
					Type: optimizer.IssueWhereIndexInvalidOp,
				},
				{
					Type: optimizer.IssueFullTableScan,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{{
								Type: optimizer.SugCreateIndex,
								SQL:  "CREATE INDEX idx_users_age_created_at ON users (age, created_at)",
							}},
						},
					},
				},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// LIKE 前导通配（WHERE_LIKE_FUZZY_MATCH）
	t.Run("where_like_leading_wildcard_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "where like leading wildcard should be reported",
			SQL:         "SELECT id FROM users WHERE name LIKE '%123'",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueType("WHERE_LIKE_FUZZY_MATCH")}},
		}
		runMySQLAuditCase(t, env, c)
	})
	// LIKE 后导通配，创建索引
	t.Run("where_like_trailing_wildcard_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "where like trailing wildcard should be reported",
			SQL:  "SELECT id FROM users WHERE name LIKE '123%'",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueFullTableScan,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{{
								Type: optimizer.SugCreateIndex,
								SQL:  "CREATE INDEX idx_users_name ON users (name)",
							}},
						},
					},
				},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 隐式类型转换（WHERE_CHECK_INDEX_VAL_TYPE）
	t.Run("implicit_conversion_on_indexed_column_should_avoid_full_table_scan", func(t *testing.T) {
		c := auditCase{
			Name: "implicit conversion on indexed column should avoid full table scan",
			BeforeSQL: []string{
				"CREATE INDEX idx_rt_users_city_val_type ON users (city)",
			},
			AfterSQL: []string{
				"DROP INDEX idx_rt_users_city_val_type ON users",
			},
			TouchedTables: []string{"users"},
			SQL:           "SELECT id FROM users WHERE city = 123",
			ForbidIssue:   []string{"FULL_TABLE_SCAN"},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 不适合建立索引的列
	t.Run("long_text_fuzzy_match_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "long text fuzzy match should be reported",
			SQL:  "SELECT id FROM logs WHERE log_text LIKE 'payload%'",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueFullTableScan},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	t.Run("long_text_fuzzy_match_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "long text fuzzy match should be reported",
			SQL:  "SELECT id FROM logs WHERE log_text LIKE 'payload'",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueWhereLikeNoWildcard},
				{Type: optimizer.IssueFullTableScan},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 函数作用在索引列（WHERE_INDEX_INVALID_OP）
	t.Run("function_on_indexed_column_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "function on indexed column should be reported",
			BeforeSQL: []string{
				"CREATE INDEX idx_rt_users_created_at_func ON users (created_at)",
			},
			AfterSQL: []string{
				"DROP INDEX idx_rt_users_created_at_func ON users",
			},
			TouchedTables: []string{"users"},
			SQL:           "SELECT id FROM users WHERE YEAR(created_at) = 2024",
			ExpectIssue: []*optimizer.Issue{{
				Type:    optimizer.IssueWhereIndexInvalidOp,
				Message: "Function or operation on indexed column created_at will invalidate the index"}},
		}
		runMySQLAuditCase(t, env, c)
	})

	// WHERE 表达式运算
	t.Run("where_function_on_column_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "where function on column should be reported",
			SQL:  "SELECT id FROM users WHERE YEAR(created_at) = 2024",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueWhereIndexInvalidOp},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 无 WHERE 条件
	t.Run("query_without_where_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "query without where should be reported",
			SQL:         "SELECT id FROM users",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueWhereNoWhere}},
		}
		runMySQLAuditCase(t, env, c)
	})
}

func runMySQLAuditSortGroupCases(t *testing.T, env *mysqlAuditIntegrationEnv) {
	// LIMIT 无 ORDER BY（LIMIT_NO_ORDER_BY）
	t.Run("limit_without_order_by_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "limit without order by should be reported",
			SQL:         "SELECT id FROM users WHERE age = 20 LIMIT 20",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueLimitNoOrderBy}},
		}
		runMySQLAuditCase(t, env, c)
	})

	// GROUP BY 涉及不同表（GROUPBY_DIFF_TABLE）
	t.Run("group_by_different_tables_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "group by different tables should be reported",
			SQL:         "SELECT u.city, o.status, COUNT(*) FROM users u JOIN orders o ON u.id=o.user_id GROUP BY u.city, o.status",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueGroupByDiffTable}},
		}
		runMySQLAuditCase(t, env, c)
	})

	// GROUP BY 无 ORDER BY（GROUPBY_NO_ORDER_BY）
	t.Run("group_by_without_order_by_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "group by without order by should be reported",
			SQL:         "SELECT city, COUNT(*) FROM users GROUP BY city",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueGroupByNoOrderBy}},
		}
		runMySQLAuditCase(t, env, c)
	})
}

func runMySQLAuditJoinCases(t *testing.T, env *mysqlAuditIntegrationEnv) {
	// JOIN 无 ON 条件（JOIN_NO_CONDITION）
	t.Run("join_without_condition_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "join without condition should be reported",
			SQL:         "SELECT u.id FROM users u JOIN orders o WHERE u.id < 10",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueJoinNoCondition}},
		}
		runMySQLAuditCase(t, env, c)
	})

	// JOIN ON 列有函数/运算（JOIN_ON_OP_COL）
	t.Run("join_on_expression_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "join on expression should be reported",
			SQL:  "SELECT u.id FROM users u JOIN orders o ON u.id + 1 = o.user_id WHERE u.id < 1000",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueJoinOnOpCol},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// JOIN ON 缺索引（JOIN_ON_NOT_INDEX_AST）
	t.Run("join_on_non_indexed_columns_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "join on non indexed columns should be reported",
			SQL:  "SELECT users.id FROM users JOIN orders ON users.age = orders.status WHERE users.id < 1000",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueJoinNoIndex},
				{Type: optimizer.IssueJoinOnColTypeMismatch},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// JOIN：join on缺乏索引：建立索引（JOIN_NO_INDEX / JOIN_BUFFER_USED）
	t.Run("join_should_report_missing_index_and_join_buffer", func(t *testing.T) {
		c := auditCase{
			Name: "join should report missing index and join buffer",
			SQL:  "SELECT u.id FROM users u JOIN orders o ON u.city = o.status WHERE u.id < 1000",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueJoinNoIndex},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// JOIN 表数量超限（JOIN_MAX_TABLE）
	t.Run("join_table_count_over_limit_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "join table count over limit should be reported",
			SQL:  "SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id JOIN logs l ON l.id=u.id JOIN orders o2 ON o2.id=o.id WHERE u.age < 10",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueJoinMaxTable},
			},
		}
		runMySQLAuditCase(t, env, c)
	})
}

func runMySQLAuditSubqueryCases(t *testing.T, env *mysqlAuditIntegrationEnv) {
	// WHERE 标量子查询（WHERE_SCALAR_SUBQUERY）
	t.Run("where_scalar_subquery_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "where scalar subquery should be reported",
			SQL:         "SELECT u.id FROM users u WHERE u.id = (SELECT MAX(o.user_id) FROM orders o WHERE o.status='PAID')",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueWhereScalarSubquery}},
		}
		runMySQLAuditCase(t, env, c)
	})

	// SELECT 标量子查询（SELECT_SCALAR_SUBQUERY）+ 相关子查询（DEPENDENT_SUBQUERY）
	t.Run("select_scalar_subquery_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "select scalar subquery should be reported",
			SQL:  "SELECT u.id, (SELECT MAX(o.amount) FROM orders o WHERE o.user_id = u.id) AS mx FROM users u WHERE u.id < 100",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueDependentSubquery},
				{Type: optimizer.IssueSelectScalarSubquery},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 子查询嵌套层级过深（MAX_NESTED_SUBQUERY）
	t.Run("too_deep_nested_subquery_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "too deep nested subquery should be reported",
			SQL:  "SELECT id FROM users WHERE id IN (SELECT id FROM orders WHERE id IN (SELECT id FROM orders WHERE id IN (SELECT id FROM orders WHERE id IN (SELECT id FROM orders WHERE amount > 1))))",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueMaxNestedSubquery},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// 子查询数量过多（MAX_SUBQUERY_COUNT）
	t.Run("too_many_subqueries_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "too many subqueries should be reported",
			SQL:  "SELECT id, (SELECT MAX(id) FROM orders) a1, (SELECT MAX(id) FROM users) a2, (SELECT MAX(id) FROM logs) a3, (SELECT MIN(id) FROM orders) a4, (SELECT MIN(id) FROM users) a5, (SELECT MIN(id) FROM logs) a6, (SELECT COUNT(*) FROM orders) a7, (SELECT COUNT(*) FROM users) a8, (SELECT COUNT(*) FROM logs) a9, (SELECT AVG(id) FROM orders) a10, (SELECT AVG(id) FROM users) a11 FROM users WHERE id < 10",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueMaxSubqueryCount},
				{Type: optimizer.IssueMaxNestedSubquery},
				{Type: optimizer.IssueSelectScalarSubquery},
				{Type: optimizer.IssueWhereNoWhere, Table: "orders"},
				{Type: optimizer.IssueWhereNoWhere, Table: "logs"},
				{Type: optimizer.IssueWhereNoWhere, Table: "users"},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// CTE 单次引用却物化（CTE_SINGLE_REF_MATERIALIZE）
	t.Run("single_referenced_cte_materialization_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "single referenced cte materialization should be reported",
			SQL:  "WITH c AS (SELECT user_id FROM orders WHERE amount > 1000) SELECT COUNT(*) FROM c",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueCTESingleRefMaterialize},
				{Type: optimizer.IssueFullTableScan,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_orders_amount ON orders (amount)",
								},
							},
						},
					},
				},
				{Type: optimizer.IssueWhereNoWhere, Table: "c"},
			},
		}
		runMySQLAuditCase(t, env, c)
	})

	// WHERE 中 OR：跨表导致索引失效（WHERE_OR_DIFF_TABLE）
	t.Run("where_or_across_join_tables_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "where or across join tables should be reported",
			SQL:  "SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id WHERE (u.age=20 OR o.status='PAID')",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueWhereOrDiffTable},
			},
		}
		runMySQLAuditCase(t, env, c)
	})
}

func runMySQLAuditSQLStyleCases(t *testing.T, env *mysqlAuditIntegrationEnv) {
	// SELECT *（SELECT_STAR）
	t.Run("select_star_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "select star should be reported",
			SQL:         "SELECT * FROM users WHERE id = 42",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueSelectStar}},
		}
		runMySQLAuditCase(t, env, c)
	})
}
