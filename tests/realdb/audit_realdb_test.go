package realdb_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	gomysql "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
)

func TestRealDBAuditSuite(t *testing.T) {
	suite.Run(t, new(realDBAuditSuite))
}

func TestI18N(t *testing.T) {
	defaultDSN := "root:root@tcp(127.0.0.1:3306)/test_gunyu?charset=utf8mb4&parseTime=True&loc=Local"
	dsn := mustGetRealDBDSN(t, defaultDSN)
	catalog := locale.NewCatalog()
	require.NoError(t, catalog.LoadTranslateFiles(
		filepath.Join("..", "..", "locales", "common", "zh.toml"),
		filepath.Join("..", "..", "locales", "mysql", "zh.toml"),
	))

	agentEN, err := mysql.NewAgent(
		context.Background(),
		dsn,
		mysql.WithDefaultLanguage("en"),
		mysql.WithLocaleCatalog(catalog),
	)
	require.NoError(t, err)
	defer agentEN.Close()

	agentZH, err := mysql.NewAgent(
		context.Background(),
		dsn,
		mysql.WithDefaultLanguage("zh"),
		mysql.WithLocaleCatalog(catalog),
	)
	require.NoError(t, err)
	defer agentZH.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("default_language_en", func(t *testing.T) {
		result, err := agentEN.Audit(ctx, "SELECT * FROM users")
		require.NoError(t, err)
		found := false
		for _, issue := range result.Issues {
			if issue != nil && issue.Type == optimizer.IssueSelectStar {
				require.Contains(t, issue.Message, "SELECT *")
				found = true
				break
			}
		}
		require.True(t, found, "expected SELECT STAR issue with English message")
	})

	t.Run("default_language_zh", func(t *testing.T) {
		result, err := agentZH.Audit(ctx, "SELECT * FROM users")
		require.NoError(t, err)
		found := false
		for _, issue := range result.Issues {
			if issue != nil && issue.Type == optimizer.IssueSelectStar {
				require.Contains(t, issue.Message, "避免")
				found = true
				break
			}
		}
		require.True(t, found, "expected SELECT STAR issue with Chinese message")
	})

	t.Run("request_language_override_zh", func(t *testing.T) {
		result, err := agentEN.Audit(ctx, "SELECT * FROM users", mysql.WithRequestLanguage("zh"))
		require.NoError(t, err)
		found := false
		for _, issue := range result.Issues {
			if issue != nil && issue.Type == optimizer.IssueSelectStar {
				require.Contains(t, issue.Message, "避免")
				found = true
				break
			}
		}
		require.True(t, found, "expected SELECT STAR issue with Chinese message when overridden")
	})

	t.Run("request_language_override_en", func(t *testing.T) {
		result, err := agentZH.Audit(ctx, "SELECT * FROM users", mysql.WithRequestLanguage("en"))
		require.NoError(t, err)
		found := false
		for _, issue := range result.Issues {
			if issue != nil && issue.Type == optimizer.IssueSelectStar {
				require.Contains(t, issue.Message, "SELECT *")
				found = true
				break
			}
		}
		require.True(t, found, "expected SELECT STAR issue with English message when overridden")
	})
}

const (
	realDBDSNEnv     = "SQL_GUNYU_REALDB_DSN"
	fixtureGuideFile = "cmd/realdbinit/main.go"
)

var fixtureMinRows = map[string]int64{
	"users":  50000,
	"orders": 200000,
	"logs":   200000,
}

type auditCase struct {
	Name          string
	SQL           string
	BeforeSQL     []string
	AfterSQL      []string
	TouchedTables []string
	ExpectIssue   []*optimizer.Issue
	ForbidIssue   []string
}

type realDBAuditEnv struct {
	schema string
	sqlDB  *sql.DB
	agent  *mysql.Agent
}

func mustNewRealDBAuditEnv(t *testing.T) *realDBAuditEnv {
	t.Helper()

	defaultDSN := "root:root@tcp(127.0.0.1:3306)/test_gunyu?charset=utf8mb4&parseTime=True&loc=Local"
	dsn := mustGetRealDBDSN(t, defaultDSN)
	dsnCfg, err := gomysql.ParseDSN(dsn)
	require.NoError(t, err)
	sqlDB := mustOpenSQLDB(t, dsn)

	initCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ensureFixtureReady(t, initCtx, sqlDB)

	cacheCfg := db.DefaultTableInfoCacheConfig()
	agent, err := mysql.NewAgent(
		context.Background(),
		dsn,
		mysql.WithDefaultLanguage("en"),
		mysql.WithTableInfoCacheConfig(cacheCfg),
	)
	require.NoError(t, err)

	return &realDBAuditEnv{
		schema: dsnCfg.DBName,
		sqlDB:  sqlDB,
		agent:  agent,
	}
}

func (env *realDBAuditEnv) Close() {
	if env == nil {
		return
	}
	if env.agent != nil {
		env.agent.Close()
	}
	if env.sqlDB != nil {
		_ = env.sqlDB.Close()
	}
}

func invalidateTouchedTables(env *realDBAuditEnv, tables []string) {
	if env == nil || env.agent == nil {
		return
	}
	for _, table := range tables {
		env.agent.InvalidateTableInfoCache(env.schema, table)
	}
}

func runRealDBAuditCase(t *testing.T, env *realDBAuditEnv, c auditCase) {
	t.Helper()

	ctx, caseCancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer caseCancel()

	if len(c.AfterSQL) > 0 {
		t.Cleanup(func() {
			invalidateTouchedTables(env, c.TouchedTables)
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cleanupCancel()
			if err := execSQLListBestEffort(cleanupCtx, env.sqlDB, c.AfterSQL); err != nil {
				t.Logf("cleanup after_sql failed: %v", err)
			}
			invalidateTouchedTables(env, c.TouchedTables)
		})
	}
	if len(c.BeforeSQL) > 0 || len(c.AfterSQL) > 0 {
		require.NotEmpty(t, c.TouchedTables, "cases with schema changes must declare touched tables")
		invalidateTouchedTables(env, c.TouchedTables)
	}

	execSQLList(t, ctx, env.sqlDB, c.BeforeSQL)
	invalidateTouchedTables(env, c.TouchedTables)

	t.Logf("SQL: %s", oneLineSQL(c.SQL))
	result, err := env.agent.Audit(ctx, c.SQL)
	require.NoErrorf(t, err, "audit failed")

	assertAuditCase(t, c, result)
	t.Logf("Result: %s", summarizeResult(result))
}

func runRealDBAuditIndexWhereCases(t *testing.T, env *realDBAuditEnv) {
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
	})

	// LIKE 前导通配（WHERE_LIKE_FUZZY_MATCH）
	t.Run("where_like_leading_wildcard_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "where like leading wildcard should be reported",
			SQL:         "SELECT id FROM users WHERE name LIKE '%123'",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueType("WHERE_LIKE_FUZZY_MATCH")}},
		}
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
	})

	// 不适合建立索引的列
	t.Run("long_text_fuzzy_match_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "long text fuzzy match should be reported",
			SQL:  "SELECT id FROM logs WHERE log_text LIKE 'payload%'",
			ExpectIssue: []*optimizer.Issue{
				{
					Type:    optimizer.IssueFullTableScan,
					Message: "WHERE conditions on table logs lack index coverage, but no actionable index recommendation can be generated currently",
				},
			},
		}
		runRealDBAuditCase(t, env, c)
	})

	t.Run("long_text_fuzzy_match_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "long text fuzzy match should be reported",
			SQL:  "SELECT id FROM logs WHERE log_text LIKE 'payload'",
			ExpectIssue: []*optimizer.Issue{
				{
					Type: optimizer.IssueWhereLikeNoWildcard,
				},
				{
					Type:    optimizer.IssueFullTableScan,
					Message: "WHERE conditions on table logs lack index coverage, but no actionable index recommendation can be generated currently",
				},
			},
		}
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
	})

	// WHERE 表达式运算
	t.Run("where_function_on_column_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "where function on column should be reported",
			SQL:  "SELECT id FROM users WHERE YEAR(created_at) = 2024",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueWhereOpOnColumn,
					Message: "Function or operation on WHERE condition column created_at"},
			},
		}
		runRealDBAuditCase(t, env, c)
	})

	// 无 WHERE 条件
	t.Run("query_without_where_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "query without where should be reported",
			SQL:         "SELECT id FROM users",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueWhereNoWhere}},
		}
		runRealDBAuditCase(t, env, c)
	})
}

func runRealDBAuditSortGroupCases(t *testing.T, env *realDBAuditEnv) {
	// LIMIT 无 ORDER BY（LIMIT_NO_ORDER_BY）
	t.Run("limit_without_order_by_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "limit without order by should be reported",
			SQL:         "SELECT id FROM users WHERE age = 20 LIMIT 20",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueLimitNoOrderBy}},
		}
		runRealDBAuditCase(t, env, c)
	})

	// GROUP BY 涉及不同表（GROUPBY_DIFF_TABLE）
	t.Run("group_by_different_tables_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "group by different tables should be reported",
			SQL:         "SELECT u.city, o.status, COUNT(*) FROM users u JOIN orders o ON u.id=o.user_id GROUP BY u.city, o.status",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueGroupByDiffTable}},
		}
		runRealDBAuditCase(t, env, c)
	})

	// GROUP BY 无 ORDER BY（GROUPBY_NO_ORDER_BY）
	t.Run("group_by_without_order_by_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "group by without order by should be reported",
			SQL:         "SELECT city, COUNT(*) FROM users GROUP BY city",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueGroupByNoOrderBy}},
		}
		runRealDBAuditCase(t, env, c)
	})
}

func runRealDBAuditJoinCases(t *testing.T, env *realDBAuditEnv) {
	// JOIN 无 ON 条件（JOIN_NO_CONDITION）
	t.Run("join_without_condition_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "join without condition should be reported",
			SQL:         "SELECT u.id FROM users u JOIN orders o WHERE u.id < 10",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueJoinNoCondition}},
		}
		runRealDBAuditCase(t, env, c)
	})

	// JOIN ON 列有函数/运算（JOIN_ON_OP_COL）
	t.Run("join_on_expression_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "join on expression should be reported",
			SQL:  "SELECT u.id FROM users u JOIN orders o ON u.id + 1 = o.user_id WHERE u.id < 1000",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueJoinOnOpCol},
				{Type: optimizer.IssueJoinNoIndex,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_orders_user_id ON orders (user_id)",
								},
							},
						},
					}}},
		}
		runRealDBAuditCase(t, env, c)
	})

	// JOIN ON 缺索引（JOIN_ON_NOT_INDEX_AST）
	t.Run("join_on_non_indexed_columns_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "join on non indexed columns should be reported",
			SQL:  "SELECT users.id FROM users JOIN orders ON users.age = orders.status WHERE users.id < 1000",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueJoinNoIndex, Table: "orders",
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_orders_status ON orders (status)",
								},
							},
						},
					}},
				{Type: optimizer.IssueJoinNoIndex, Table: "users",
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_users_age ON users (age)",
								},
							},
						},
					}},
				{Type: optimizer.IssueJoinOnColTypeMismatch},
			},
		}
		runRealDBAuditCase(t, env, c)
	})

	// JOIN：join on缺乏索引：建立索引（JOIN_NO_INDEX / JOIN_BUFFER_USED）
	t.Run("join_should_report_missing_index_and_join_buffer", func(t *testing.T) {
		c := auditCase{
			Name: "join should report missing index and join buffer",
			SQL:  "SELECT u.id FROM users u JOIN orders o ON u.city = o.status WHERE u.id < 1000",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueJoinNoIndex, Table: "orders",
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_orders_status ON orders (status)",
								},
							},
						},
					}},
				{Type: optimizer.IssueJoinNoIndex, Table: "users",
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_users_city ON users (city)",
								},
							},
						},
					}},
			},
		}
		runRealDBAuditCase(t, env, c)
	})

	// JOIN 表数量超限（JOIN_MAX_TABLE）
	t.Run("join_table_count_over_limit_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "join table count over limit should be reported",
			SQL:  "SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id JOIN logs l ON l.id=u.id JOIN orders o2 ON o2.id=o.id WHERE u.age < 10",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueJoinMaxTable},
				{Type: optimizer.IssueJoinNoIndex, Table: "orders",
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_orders_user_id ON orders (user_id)",
								},
							},
						},
					},
				},
				{
					Type: optimizer.IssueOptIndexScan,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_users_age ON users (age)",
								},
							},
						},
					},
				},
			},
		}
		runRealDBAuditCase(t, env, c)
	})
}

func runRealDBAuditSubqueryCases(t *testing.T, env *realDBAuditEnv) {
	// WHERE 标量子查询（WHERE_SCALAR_SUBQUERY）
	t.Run("where_scalar_subquery_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "where scalar subquery should be reported",
			SQL:         "SELECT u.id FROM users u WHERE u.id = (SELECT MAX(o.user_id) FROM orders o WHERE o.status='PAID')",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueWhereScalarSubquery}},
		}
		runRealDBAuditCase(t, env, c)
	})

	// SELECT 标量子查询（SELECT_SCALAR_SUBQUERY）+ 相关子查询（DEPENDENT_SUBQUERY）
	t.Run("select_scalar_subquery_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "select scalar subquery should be reported",
			SQL:  "SELECT u.id, (SELECT MAX(o.amount) FROM orders o WHERE o.user_id = u.id) AS mx FROM users u WHERE u.id < 100",
			ExpectIssue: []*optimizer.Issue{
				{
					Type: optimizer.IssueFullTableScan,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{{
								Type: optimizer.SugCreateIndex,
								SQL:  "CREATE INDEX idx_orders_user_id ON orders (user_id)",
							}},
						},
					},
				},
				{Type: optimizer.IssueDependentSubquery},
				{Type: optimizer.IssueSelectScalarSubquery},
			},
		}
		runRealDBAuditCase(t, env, c)
	})

	// 子查询嵌套层级过深（MAX_NESTED_SUBQUERY）
	t.Run("too_deep_nested_subquery_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "too deep nested subquery should be reported",
			SQL:  "SELECT id FROM users WHERE id IN (SELECT id FROM orders WHERE id IN (SELECT id FROM orders WHERE id IN (SELECT id FROM orders WHERE id IN (SELECT id FROM orders WHERE amount > 1))))",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueMaxNestedSubquery},
				{Type: optimizer.IssueFullTableScan,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_orders_amount ON orders (amount)",
								},
							},
						},
					}}},
		}
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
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
		runRealDBAuditCase(t, env, c)
	})

	// WHERE 中 OR：跨表导致索引失效（WHERE_OR_DIFF_TABLE）
	t.Run("where_or_across_join_tables_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name: "where or across join tables should be reported",
			SQL:  "SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id WHERE (u.age=20 OR o.status='PAID')",
			ExpectIssue: []*optimizer.Issue{
				{Type: optimizer.IssueWhereOrDiffTable},
				{Type: optimizer.IssueOptIndexScan,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_users_age ON users (age)",
								},
							},
						},
					}},
				{Type: optimizer.IssueFullTableScan,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_orders_status ON orders (status)",
								},
							},
						},
					},
				},
				{Type: optimizer.IssueJoinNoIndex,
					Suggestions: []*optimizer.Suggestion{
						{
							Actions: []*optimizer.SugAction{
								{
									SQL: "CREATE INDEX idx_orders_user_id ON orders (user_id)",
								},
							},
						},
					},
				},
			},
		}
		runRealDBAuditCase(t, env, c)
	})
}

func runRealDBAuditSQLStyleCases(t *testing.T, env *realDBAuditEnv) {
	// SELECT *（SELECT_STAR）
	t.Run("select_star_should_be_reported", func(t *testing.T) {
		c := auditCase{
			Name:        "select star should be reported",
			SQL:         "SELECT * FROM users WHERE id = 42",
			ExpectIssue: []*optimizer.Issue{{Type: optimizer.IssueSelectStar}},
		}
		runRealDBAuditCase(t, env, c)
	})
}

type realDBAuditSuite struct {
	suite.Suite
	env *realDBAuditEnv
}

func (s *realDBAuditSuite) SetupSuite() {
	s.env = mustNewRealDBAuditEnv(s.T())
}

func (s *realDBAuditSuite) TearDownSuite() {
	if s.env != nil {
		s.env.Close()
	}
}

func (s *realDBAuditSuite) TestIndexWhere() {
	runRealDBAuditIndexWhereCases(s.T(), s.env)
}

func (s *realDBAuditSuite) TestSortGroup() {
	runRealDBAuditSortGroupCases(s.T(), s.env)
}

func (s *realDBAuditSuite) TestJoin() {
	runRealDBAuditJoinCases(s.T(), s.env)
}

func (s *realDBAuditSuite) TestSubquery() {
	runRealDBAuditSubqueryCases(s.T(), s.env)
}

func (s *realDBAuditSuite) TestSQLStyle() {
	runRealDBAuditSQLStyleCases(s.T(), s.env)
}

func assertAuditCase(t *testing.T, c auditCase, result *optimizer.OptimizeResult) {
	t.Helper()

	issueTypes := collectIssueTypes(result)

	for _, want := range c.ExpectIssue {
		require.Truef(t, hasExpectedIssue(result, want),
			"expected issue %+v, got %s", want, summarizeResult(result))
	}
	requireNonePresent(t, issueTypes, c.ForbidIssue, "issue type", result)
}

func ensureFixtureReady(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()

	tables := make([]string, 0, len(fixtureMinRows))
	for table := range fixtureMinRows {
		tables = append(tables, table)
	}
	sort.Strings(tables)

	for _, table := range tables {
		minRows := fixtureMinRows[table]
		count, err := tableCount(ctx, db, table)
		require.NoErrorf(t, err,
			"fixture check failed for table %s, initialize DB first with: go run ./cmd/realdbinit (guide: %s)", table, fixtureGuideFile)
		require.GreaterOrEqualf(t, count, minRows,
			"fixture table %s has %d rows, require >= %d, initialize DB first with: go run ./cmd/realdbinit",
			table, count, minRows)
	}
}

func tableCount(ctx context.Context, db *sql.DB, table string) (int64, error) {
	var count int64
	query := fmt.Sprintf("SELECT COUNT(*) FROM %s", table)
	err := db.QueryRowContext(ctx, query).Scan(&count)
	return count, err
}

func requireNonePresent(t *testing.T, got map[string]bool, forbidden []string, field string, result *optimizer.OptimizeResult) {
	t.Helper()
	for _, ban := range forbidden {
		if got[normalizeToken(ban)] {
			require.Failf(t, "unexpected "+field,
				"found forbidden %q, got %s", ban, summarizeResult(result))
		}
	}
}

func hasExpectedIssue(result *optimizer.OptimizeResult, want *optimizer.Issue) bool {
	if want == nil || result == nil {
		return false
	}
	for _, got := range result.Issues {
		if issueMatchesExpected(want, got) {
			return true
		}
	}
	return false
}

func issueMatchesExpected(want, got *optimizer.Issue) bool {
	if want == nil || got == nil {
		return false
	}
	if strings.TrimSpace(want.ID) != "" && want.ID != got.ID {
		return false
	}
	if strings.TrimSpace(want.Rule) != "" && want.Rule != got.Rule {
		return false
	}
	if want.Source != "" && normalizeToken(string(want.Source)) != normalizeToken(string(got.Source)) {
		return false
	}
	if want.Category != "" && normalizeToken(string(want.Category)) != normalizeToken(string(got.Category)) {
		return false
	}
	if want.Type != "" && normalizeToken(string(want.Type)) != normalizeToken(string(got.Type)) {
		return false
	}
	if want.Severity != 0 && want.Severity != got.Severity {
		return false
	}
	if strings.TrimSpace(want.Clause) != "" && normalizeToken(want.Clause) != normalizeToken(got.Clause) {
		return false
	}
	if strings.TrimSpace(want.Table) != "" && strings.EqualFold(strings.TrimSpace(want.Table), strings.TrimSpace(got.Table)) == false {
		return false
	}
	if strings.TrimSpace(want.TableAlias) != "" && strings.EqualFold(strings.TrimSpace(want.TableAlias), strings.TrimSpace(got.TableAlias)) == false {
		return false
	}
	if len(want.Columns) > 0 && !equalNormalizedTokens(want.Columns, got.Columns) {
		return false
	}
	if want.QueryBlockID != 0 && want.QueryBlockID != got.QueryBlockID {
		return false
	}
	if strings.TrimSpace(want.PlanPath) != "" && strings.TrimSpace(want.PlanPath) != strings.TrimSpace(got.PlanPath) {
		return false
	}
	if want.ExplainLine != 0 && want.ExplainLine != got.ExplainLine {
		return false
	}
	if strings.TrimSpace(want.ExprSQL) != "" && strings.TrimSpace(want.ExprSQL) != strings.TrimSpace(got.ExprSQL) {
		return false
	}
	if want.StartOffset != 0 && want.StartOffset != got.StartOffset {
		return false
	}
	if want.EndOffset != 0 && want.EndOffset != got.EndOffset {
		return false
	}
	if want.StartLine != 0 && want.StartLine != got.StartLine {
		return false
	}
	if want.StartColumn != 0 && want.StartColumn != got.StartColumn {
		return false
	}
	if want.EndLine != 0 && want.EndLine != got.EndLine {
		return false
	}
	if want.EndColumn != 0 && want.EndColumn != got.EndColumn {
		return false
	}
	if strings.TrimSpace(want.LocationKey) != "" && strings.TrimSpace(want.LocationKey) != strings.TrimSpace(got.LocationKey) {
		return false
	}
	if strings.TrimSpace(want.Message) != "" && strings.TrimSpace(want.Message) != strings.TrimSpace(got.Message) {
		return false
	}
	if strings.TrimSpace(want.Detail) != "" && strings.TrimSpace(want.Detail) != strings.TrimSpace(got.Detail) {
		return false
	}
	if strings.TrimSpace(want.AccessType) != "" && normalizeToken(want.AccessType) != normalizeToken(got.AccessType) {
		return false
	}
	if strings.TrimSpace(want.CurrentKey) != "" && strings.TrimSpace(want.CurrentKey) != strings.TrimSpace(got.CurrentKey) {
		return false
	}
	if strings.TrimSpace(want.PossibleKeys) != "" && strings.TrimSpace(want.PossibleKeys) != strings.TrimSpace(got.PossibleKeys) {
		return false
	}
	if want.Rows != 0 && want.Rows != got.Rows {
		return false
	}
	if want.Filtered != 0 && want.Filtered != got.Filtered {
		return false
	}
	if strings.TrimSpace(want.Extra) != "" && normalizeToken(want.Extra) != normalizeToken(got.Extra) {
		return false
	}
	return true
}

func equalNormalizedTokens(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left := make([]string, len(a))
	right := make([]string, len(b))
	for i := range a {
		left[i] = normalizeToken(a[i])
	}
	for i := range b {
		right[i] = normalizeToken(b[i])
	}
	sort.Strings(left)
	sort.Strings(right)
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func collectIssueTypes(result *optimizer.OptimizeResult) map[string]bool {
	set := make(map[string]bool)
	if result == nil {
		return set
	}
	for _, issue := range result.Issues {
		if issue == nil {
			continue
		}
		set[normalizeToken(string(issue.Type))] = true
	}
	return set
}

func collectSuggestionActionTypes(result *optimizer.OptimizeResult) map[string]bool {
	set := make(map[string]bool)
	if result == nil {
		return set
	}
	for _, issue := range result.Issues {
		if issue == nil {
			continue
		}
		for _, suggestion := range issue.Suggestions {
			for _, action := range suggestion.Actions {
				set[normalizeToken(string(action.Type))] = true
			}
		}
	}
	return set
}

func collectSuggestionActionSQL(result *optimizer.OptimizeResult) []string {
	var sqlList []string
	if result == nil {
		return sqlList
	}
	for _, issue := range result.Issues {
		if issue == nil {
			continue
		}
		for _, suggestion := range issue.Suggestions {
			for _, action := range suggestion.Actions {
				sqlList = append(sqlList, strings.TrimSpace(action.SQL))
			}
		}
	}
	return sqlList
}

func summarizeResult(result *optimizer.OptimizeResult) string {
	issueTypes := make([]string, 0)
	for k := range collectIssueTypes(result) {
		issueTypes = append(issueTypes, k)
	}
	sort.Strings(issueTypes)

	actionTypes := make([]string, 0)
	for k := range collectSuggestionActionTypes(result) {
		actionTypes = append(actionTypes, k)
	}
	sort.Strings(actionTypes)

	actions := collectSuggestionActionSQL(result)
	return fmt.Sprintf("issues=%v suggestion_actions=%v action_sql=%v", issueTypes, actionTypes, actions)
}

func normalizeToken(v string) string {
	return strings.ToUpper(strings.TrimSpace(v))
}

func oneLineSQL(sqlText string) string {
	return strings.Join(strings.Fields(sqlText), " ")
}

func execSQLList(t *testing.T, ctx context.Context, db *sql.DB, sqlList []string) {
	t.Helper()
	require.NoError(t, execSQLListBestEffort(ctx, db, sqlList))
}

func execSQLListBestEffort(ctx context.Context, db *sql.DB, sqlList []string) error {
	for i, sqlText := range sqlList {
		stmt := strings.TrimSpace(sqlText)
		if stmt == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec sql list failed at index %d: %s, err=%w", i, oneLineSQL(stmt), err)
		}
	}
	return nil
}

func mustGetRealDBDSN(t *testing.T, defaultDSN string) string {
	t.Helper()

	if testing.Short() {
		t.Skip("skip real db integration test in short mode")
	}
	dsn := strings.TrimSpace(os.Getenv(realDBDSNEnv))
	if dsn == "" {
		dsn = defaultDSN
	}

	if dsn == "" {
		t.Skipf("set %s to run real db integration tests", realDBDSNEnv)
	}

	cfg, err := gomysql.ParseDSN(dsn)
	require.NoError(t, err, "invalid mysql dsn in %s", realDBDSNEnv)
	require.NotEmpty(t, cfg.DBName, "dsn in %s must include database name", realDBDSNEnv)

	return dsn
}

func mustOpenSQLDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()

	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, db.PingContext(ctx))

	return db
}
