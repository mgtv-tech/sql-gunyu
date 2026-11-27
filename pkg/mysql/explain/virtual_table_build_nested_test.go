package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExplain_MultiLevelNestedSubquery(t *testing.T) {

	// 5层嵌套子查询，包含多种复杂特性：
	// - 派生表（FROM子查询）
	// - 多表 JOIN
	// - 标量子查询（SELECT列表）
	// - EXISTS 子查询
	// - IN 子查询（多层嵌套）
	// - GROUP BY + HAVING
	// - ORDER BY + LIMIT
	//
	// Level 1: 主查询 - 从派生表查询，包含 JOIN
	// Level 2: 派生表子查询 - users JOIN orders
	// Level 3: SELECT 列表中的标量子查询 - 计算订单总额
	// Level 4: WHERE 中的 EXISTS 子查询 - 检查 logs 记录
	// Level 5: EXISTS 内部的 IN 子查询 - 多层嵌套验证
	query := `
		SELECT 
			derived.user_id,
			derived.user_name,
			derived.total_orders,
			derived.avg_age,
			-- Level 3: 标量子查询 - 计算该用户的最大订单金额
			(
				SELECT MAX(o2.amount)
				FROM orders o2
				WHERE o2.user_id = derived.user_id
				  AND o2.id IN (
					-- 嵌套：只统计有日志记录的订单
					SELECT CAST(SUBSTRING_INDEX(SUBSTRING_INDEX(log_text, ':', 2), ':', -1) AS UNSIGNED)
					FROM logs
					WHERE log_text LIKE 'order:%:%'
					  AND id > 500
				  )
			) AS max_order_amount
		FROM (
			-- Level 2: 派生表 - 聚合用户订单信息
			SELECT 
				u.id AS user_id,
				u.name AS user_name,
				COUNT(DISTINCT o.id) AS total_orders,
				AVG(u.age) AS avg_age,
				SUM(o.amount) AS total_amount
			FROM users u
			INNER JOIN orders o ON u.id = o.user_id
			WHERE u.age > 18
			  AND o.amount > 50
			GROUP BY u.id, u.name
			HAVING COUNT(o.id) >= 2
		) AS derived
		-- Level 4: EXISTS 子查询 - 验证用户有相关日志
		WHERE EXISTS (
			SELECT 1
			FROM logs l
			WHERE l.log_text LIKE CONCAT('user:', derived.user_id, '%')
			  AND l.id > 1000
			  -- Level 5: IN 子查询 - 验证用户在活跃用户列表中
			  AND derived.user_id IN (
				SELECT DISTINCT o3.user_id
				FROM orders o3
				WHERE o3.amount > 100
				  -- 再嵌套一层：验证订单状态在特定日志中
				  AND o3.id IN (
					SELECT CAST(SUBSTRING_INDEX(log_text, ':', -1) AS UNSIGNED)
					FROM logs
					WHERE log_text LIKE 'order:%:completed'
					  AND id > 800
				  )
			  )
		)
		ORDER BY derived.total_orders DESC, derived.total_amount DESC
		LIMIT 20
	`

	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "1732616661.98"
    },
    "ordering_operation": {
      "using_temporary_table": true,
      "using_filesort": true,
      "cost_info": {
        "sort_cost": "32967.00"
      },
      "duplicates_removal": {
        "using_temporary_table": true,
        "nested_loop": [
          {
            "table": {
              "table_name": "logs",
              "access_type": "range",
              "possible_keys": [
                "PRIMARY"
              ],
              "key": "PRIMARY",
              "used_key_parts": [
                "id"
              ],
              "key_length": "8",
              "rows_examined_per_scan": 148764,
              "rows_produced_per_join": 16527,
              "filtered": "11.11",
              "cost_info": {
                "read_cost": "28138.64",
                "eval_cost": "1652.77",
                "prefix_cost": "29791.41",
                "data_read_per_join": "516K"
              },
              "used_columns": [
                "id",
                "log_text"
              ],
              "attached_condition": "((test2.logs.log_text like 'order:%:completed') and (test2.logs.id > 800))"
            }
          },
          {
            "table": {
              "table_name": "o3",
              "access_type": "eq_ref",
              "possible_keys": [
                "PRIMARY",
                "idx_user_id"
              ],
              "key": "PRIMARY",
              "used_key_parts": [
                "id"
              ],
              "key_length": "8",
              "ref": [
                "func"
              ],
              "rows_examined_per_scan": 1,
              "rows_produced_per_join": 5508,
              "filtered": "33.33",
              "cost_info": {
                "read_cost": "4131.92",
                "eval_cost": "550.87",
                "prefix_cost": "35576.09",
                "data_read_per_join": "602K"
              },
              "used_columns": [
                "id",
                "user_id",
                "amount"
              ],
              "attached_condition": "((test2.o3.amount > 100.00) and (test2.o3.id = cast(substring_index(test2.logs.log_text,':',<cache>(-(1))) as unsigned)))"
            }
          },
          {
            "table": {
              "table_name": "derived",
              "access_type": "ref",
              "possible_keys": [
                "<auto_key0>"
              ],
              "key": "<auto_key0>",
              "used_key_parts": [
                "user_id"
              ],
              "key_length": "8",
              "ref": [
                "test2.o3.user_id"
              ],
              "rows_examined_per_scan": 10,
              "rows_produced_per_join": 55098,
              "filtered": "100.00",
              "cost_info": {
                "read_cost": "13774.61",
                "eval_cost": "5509.85",
                "prefix_cost": "54860.55",
                "data_read_per_join": "13M"
              },
              "used_columns": [
                "user_id",
                "user_name",
                "total_orders",
                "avg_age",
                "total_amount"
              ],
              "materialized_from_subquery": {
                "using_temporary_table": true,
                "dependent": false,
                "cacheable": true,
                "query_block": {
                  "select_id": 4,
                  "cost_info": {
                    "query_cost": "76010.84"
                  },
                  "grouping_operation": {
                    "using_temporary_table": true,
                    "using_filesort": true,
                    "cost_info": {
                      "sort_cost": "32967.04"
                    },
                    "nested_loop": [
                      {
                        "table": {
                          "table_name": "o",
                          "access_type": "ALL",
                          "possible_keys": [
                            "idx_user_id"
                          ],
                          "rows_examined_per_scan": 197824,
                          "rows_produced_per_join": 65934,
                          "filtered": "33.33",
                          "cost_info": {
                            "read_cost": "13373.18",
                            "eval_cost": "6593.47",
                            "prefix_cost": "19966.65",
                            "data_read_per_join": "7M"
                          },
                          "used_columns": [
                            "id",
                            "user_id",
                            "amount"
                          ],
                          "attached_condition": "((test2.o.amount > 50.00) and (test2.o.user_id is not null))"
                        }
                      },
                      {
                        "table": {
                          "table_name": "u",
                          "access_type": "eq_ref",
                          "possible_keys": [
                            "PRIMARY",
                            "idx_age"
                          ],
                          "key": "PRIMARY",
                          "used_key_parts": [
                            "id"
                          ],
                          "key_length": "8",
                          "ref": [
                            "test2.o.user_id"
                          ],
                          "rows_examined_per_scan": 1,
                          "rows_produced_per_join": 32967,
                          "filtered": "50.00",
                          "cost_info": {
                            "read_cost": "16483.68",
                            "eval_cost": "3296.70",
                            "prefix_cost": "43043.81",
                            "data_read_per_join": "13M"
                          },
                          "used_columns": [
                            "id",
                            "name",
                            "age"
                          ],
                          "attached_condition": "(test2.u.age > 18)"
                        }
                      }
                    ]
                  }
                }
              }
            }
          },
          {
            "table": {
              "table_name": "l",
              "access_type": "range",
              "possible_keys": [
                "PRIMARY"
              ],
              "key": "PRIMARY",
              "used_key_parts": [
                "id"
              ],
              "key_length": "8",
              "rows_examined_per_scan": 148764,
              "rows_produced_per_join": 32967,
              "filtered": "11.11",
              "using_join_buffer": "hash join",
              "cost_info": {
                "read_cost": "821793846.15",
                "eval_cost": "3296.70",
                "prefix_cost": "1732583694.98",
                "data_read_per_join": "1M"
              },
              "used_columns": [
                "id",
                "log_text"
              ],
              "attached_condition": "((test2.l.log_text like concat('user:',derived.user_id,'%')) and (test2.l.id > 1000))"
            }
          }
        ]
      },
      "select_list_subqueries": [
        {
          "dependent": true,
          "cacheable": false,
          "query_block": {
            "select_id": 2,
            "cost_info": {
              "query_cost": "31446.21"
            },
            "nested_loop": [
              {
                "table": {
                  "table_name": "o2",
                  "access_type": "ref",
                  "possible_keys": [
                    "PRIMARY",
                    "idx_user_id"
                  ],
                  "key": "idx_user_id",
                  "used_key_parts": [
                    "user_id"
                  ],
                  "key_length": "9",
                  "ref": [
                    "derived.user_id"
                  ],
                  "rows_examined_per_scan": 2,
                  "rows_produced_per_join": 2,
                  "filtered": "100.00",
                  "cost_info": {
                    "read_cost": "0.57",
                    "eval_cost": "0.23",
                    "prefix_cost": "0.80",
                    "data_read_per_join": "257"
                  },
                  "used_columns": [
                    "id",
                    "user_id",
                    "amount"
                  ]
                }
              },
              {
                "table": {
                  "table_name": "<subquery3>",
                  "access_type": "eq_ref",
                  "key": "<auto_distinct_key>",
                  "key_length": "9",
                  "ref": [
                    "test2.o2.id"
                  ],
                  "rows_examined_per_scan": 1,
                  "attached_condition": "(test2.o2.id = <subquery3>.CAST(SUBSTRING_INDEX(SUBSTRING_INDEX(log_text, ':', 2), ':', -1) AS UNSIGNED))",
                  "materialized_from_subquery": {
                    "using_temporary_table": true,
                    "query_block": {
                      "table": {
                        "table_name": "logs",
                        "access_type": "range",
                        "possible_keys": [
                          "PRIMARY"
                        ],
                        "key": "PRIMARY",
                        "used_key_parts": [
                          "id"
                        ],
                        "key_length": "8",
                        "rows_examined_per_scan": 148764,
                        "rows_produced_per_join": 16527,
                        "filtered": "11.11",
                        "cost_info": {
                          "read_cost": "28138.64",
                          "eval_cost": "1652.77",
                          "prefix_cost": "29791.41",
                          "data_read_per_join": "516K"
                        },
                        "used_columns": [
                          "id",
                          "log_text"
                        ],
                        "attached_condition": "((test2.logs.log_text like 'order:%:%') and (test2.logs.id > 500))"
                      }
                    }
                  }
                }
              }
            ]
          }
        }
      ]
    }
  }
}`

	explainResult := parseExplainJSON(t, explainJson)

	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	//
	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	require.NoError(t, err)
	require.NotNil(t, result)

	// ============================================
	// 验证主查询结构
	// ============================================
	require.Len(t, result.Children, 1)
	//assert.Equal(t, 1732616661.98, result.GetCostInfo().QueryCost)
	//assert.Equal(t, 32967.00, result.GetCostInfo().SortCost)

	derived := result
	assert.Equal(t, "derived", derived.GetNameL())
	require.NotNil(t, derived.TableAccess)
	require.NotNil(t, derived.GetCostInfo())
	assert.NotNil(t, derived.WhereExpr)
	assert.Equal(t, 13774.61, derived.GetCostInfo().ReadCost)
	assert.Equal(t, 54860.55, derived.GetCostInfo().PrefixCost)
	require.Len(t, derived.Children, 1)

	fromJoin := derived.Children[0]
	require.NotNil(t, fromJoin)
	assert.True(t, fromJoin.IsJoin())
	assert.True(t, fromJoin.HasGroupBy())
	require.Len(t, fromJoin.Children, 2)

	require.NotNil(t, fromJoin.Children[0])
	assert.Equal(t, "u", fromJoin.Children[0].GetAsNameL())
	require.NotNil(t, fromJoin.Children[0].TableAccess)
	require.NotNil(t, fromJoin.Children[0].GetCostInfo())
	assert.Equal(t, 16483.68, fromJoin.Children[0].GetCostInfo().ReadCost)
	assert.Equal(t, 3296.70, fromJoin.Children[0].GetCostInfo().EvalCost)
	assert.Equal(t, "u", fromJoin.Children[0].TableAccess.TableName)
	require.NotNil(t, fromJoin.Children[1])
	assert.Equal(t, "o", fromJoin.Children[1].GetAsNameL())
	require.NotNil(t, fromJoin.Children[1].TableAccess)
	require.NotNil(t, fromJoin.Children[1].GetCostInfo())
	assert.Equal(t, 13373.18, fromJoin.Children[1].GetCostInfo().ReadCost)
	assert.Equal(t, 6593.47, fromJoin.Children[1].GetCostInfo().EvalCost)
	assert.Equal(t, "o", fromJoin.Children[1].TableAccess.TableName)

	// whereSubs: alias l / o3 remain uniquely mappable.
	require.Len(t, result.WhereSubs, 1)
	logsAlias := result.WhereSubs[0]
	require.NotNil(t, logsAlias)
	assert.Equal(t, "l", logsAlias.GetAsNameL())
	require.NotNil(t, logsAlias.TableAccess)
	require.NotNil(t, logsAlias.GetCostInfo())
	assert.Equal(t, 1732583694.98, logsAlias.GetCostInfo().PrefixCost)
	assert.Equal(t, 821793846.15, logsAlias.GetCostInfo().ReadCost)
	assert.Equal(t, 3296.70, logsAlias.GetCostInfo().EvalCost)
	assert.Equal(t, "l", logsAlias.TableAccess.TableName)

	require.Len(t, logsAlias.WhereSubs, 1)
	ordersAlias := logsAlias.WhereSubs[0]
	require.NotNil(t, ordersAlias)
	assert.Equal(t, "o3", ordersAlias.GetAsNameL())
	require.NotNil(t, ordersAlias.TableAccess)
	require.NotNil(t, ordersAlias.GetCostInfo())
	assert.Equal(t, 35576.09, ordersAlias.GetCostInfo().PrefixCost)
	assert.Equal(t, 4131.92, ordersAlias.GetCostInfo().ReadCost)
	assert.Equal(t, "o3", ordersAlias.TableAccess.TableName)

	// Each SELECT has its own query-block ID, so the two unaliased `logs`
	// (scalar IN + EXISTS IN) are uniquely MAPPED rather than same-block ambiguous.
	require.Len(t, ordersAlias.WhereSubs, 1)
	innerLogs := ordersAlias.WhereSubs[0]
	require.NotNil(t, innerLogs)
	require.NotNil(t, innerLogs.GetTable())
	assert.Equal(t, "logs", innerLogs.GetTable().Name.O)
	require.NotNil(t, innerLogs.ExplainBinding)
	require.Equal(t, ExplainRelationMapped, innerLogs.ExplainBinding.Status)
	require.NotNil(t, innerLogs.TableAccess)
	require.NotNil(t, innerLogs.GetCostInfo())
	assert.Equal(t, 28138.64, innerLogs.GetCostInfo().ReadCost)
	assert.Equal(t, 29791.41, innerLogs.GetCostInfo().PrefixCost)
	assert.Equal(t, "logs", innerLogs.TableAccess.TableName)

	var unaliasedLogs []*VirtualTable
	result.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsPhysical() && node.GetRealNameL() == "logs" && !node.HasExplicitAlias() {
			unaliasedLogs = append(unaliasedLogs, node)
		}
		return true
	})
	require.GreaterOrEqual(t, len(unaliasedLogs), 2)
	for _, logs := range unaliasedLogs {
		require.NotNil(t, logs.ExplainBinding)
		require.Equal(t, ExplainRelationMapped, logs.ExplainBinding.Status)
		require.NotNil(t, logs.TableAccess)
		require.NotNil(t, logs.GetCostInfo())
	}
}

func TestExplain_DeepNestedSubqueryWithJoin(t *testing.T) {

	// 3层嵌套 + JOIN：使用 test2 数据库的表（users, orders, logs）
	// Level 1: users JOIN orders
	// Level 2: EXISTS 子查询（从 logs 表）
	// Level 3: IN 子查询（从 orders 表的子查询）
	query := `
		SELECT u.id, u.name, COUNT(o.id) as order_count
		FROM users u
		JOIN orders o ON u.id = o.user_id
		WHERE u.age > 20
		  AND EXISTS (
			SELECT 1
			FROM logs l
			WHERE l.id > 1000
			  AND l.log_text LIKE CONCAT('user:', u.id, '%')
			  AND u.id IN (
				SELECT DISTINCT user_id
				FROM orders
				WHERE amount > 50
				  AND status = 'completed'
			  )
		  )
		GROUP BY u.id, u.name
		HAVING order_count >= 1
		ORDER BY order_count DESC
		LIMIT 10
	`

	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "103686325.99"
    },
    "ordering_operation": {
      "using_filesort": true,
      "grouping_operation": {
        "using_temporary_table": true,
        "using_filesort": false,
        "nested_loop": [
          {
            "duplicates_removal": {
              "using_temporary_table": true,
              "nested_loop": [
                {
                  "table": {
                    "table_name": "orders",
                    "access_type": "ALL",
                    "possible_keys": [
                      "idx_user_id"
                    ],
                    "rows_examined_per_scan": 197824,
                    "rows_produced_per_join": 6593,
                    "filtered": "3.33",
                    "cost_info": {
                      "read_cost": "19307.30",
                      "eval_cost": "659.35",
                      "prefix_cost": "19966.65",
                      "data_read_per_join": "721K"
                    },
                    "used_columns": [
                      "id",
                      "user_id",
                      "amount",
                      "status"
                    ],
                    "attached_condition": "(((test2.orders.status = 'completed') and (test2.orders.amount > 50.00)) and (test2.orders.user_id is not null))"
                  }
                },
                {
                  "table": {
                    "table_name": "u",
                    "access_type": "eq_ref",
                    "possible_keys": [
                      "PRIMARY",
                      "idx_age"
                    ],
                    "key": "PRIMARY",
                    "used_key_parts": [
                      "id"
                    ],
                    "key_length": "8",
                    "ref": [
                      "test2.orders.user_id"
                    ],
                    "rows_examined_per_scan": 1,
                    "rows_produced_per_join": 3296,
                    "filtered": "50.00",
                    "cost_info": {
                      "read_cost": "1648.37",
                      "eval_cost": "329.67",
                      "prefix_cost": "22274.37",
                      "data_read_per_join": "1M"
                    },
                    "used_columns": [
                      "id",
                      "name",
                      "age"
                    ],
                    "attached_condition": "(test2.u.age > 20)"
                  }
                },
                {
                  "table": {
                    "table_name": "l",
                    "access_type": "range",
                    "possible_keys": [
                      "PRIMARY"
                    ],
                    "key": "PRIMARY",
                    "used_key_parts": [
                      "id"
                    ],
                    "key_length": "8",
                    "rows_examined_per_scan": 148764,
                    "rows_produced_per_join": 3296,
                    "filtered": "11.11",
                    "using_join_buffer": "hash join",
                    "cost_info": {
                      "read_cost": "49170360.82",
                      "eval_cost": "329.67",
                      "prefix_cost": "103684741.44",
                      "data_read_per_join": "103K"
                    },
                    "used_columns": [
                      "id",
                      "log_text"
                    ],
                    "attached_condition": "((test2.l.id > 1000) and (test2.l.log_text like concat('user:',test2.u.id,'%')))"
                  }
                }
              ]
            }
          },
          {
            "table": {
              "table_name": "o",
              "access_type": "ref",
              "possible_keys": [
                "idx_user_id"
              ],
              "key": "idx_user_id",
              "used_key_parts": [
                "user_id"
              ],
              "key_length": "9",
              "ref": [
                "test2.orders.user_id"
              ],
              "rows_examined_per_scan": 2,
              "rows_produced_per_join": 7581,
              "filtered": "100.00",
              "using_index": true,
              "cost_info": {
                "read_cost": "826.40",
                "eval_cost": "758.15",
                "prefix_cost": "103686325.99",
                "data_read_per_join": "829K"
              },
              "used_columns": [
                "id",
                "user_id"
              ]
            }
          }
        ]
      }
    }
  }
}`

	explainResult := parseExplainJSON(t, explainJson)

	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	//
	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 103686325.99, result.GetCostInfo().QueryCost)
	assert.Len(t, result.Children, 2)
	assert.Equal(t, "u", result.Children[0].GetAsNameL())
	assert.Equal(t, 1648.37, result.Children[0].GetCostInfo().ReadCost)
	assert.Equal(t, 329.67, result.Children[0].GetCostInfo().EvalCost)
	assert.NotNil(t, result.Children[0].TableAccess)
	assert.Equal(t, "u", result.Children[0].TableAccess.TableName)
	assert.Equal(t, "o", result.Children[1].GetAsNameL())
	assert.Equal(t, 826.40, result.Children[1].GetCostInfo().ReadCost)
	assert.Equal(t, 758.15, result.Children[1].GetCostInfo().EvalCost)
	assert.NotNil(t, result.Children[1].TableAccess)
	assert.Equal(t, "o", result.Children[1].TableAccess.TableName)

	assert.True(t, result.IsJoin())
	assert.True(t, result.HasOrderBy())
	assert.True(t, result.HasGroupBy())
	assert.NotNil(t, result.WhereExpr)

	assert.Len(t, result.WhereSubs, 1)
	assert.Equal(t, "l", result.WhereSubs[0].GetAsNameL())
	assert.Equal(t, 49170360.82, result.WhereSubs[0].GetCostInfo().ReadCost)
	assert.Equal(t, 329.67, result.WhereSubs[0].GetCostInfo().EvalCost)
	assert.NotNil(t, result.WhereSubs[0].TableAccess)
	assert.Equal(t, "l", result.WhereSubs[0].TableAccess.TableName)

	assert.Len(t, result.WhereSubs[0].WhereSubs, 1)
	assert.Equal(t, "orders", result.WhereSubs[0].WhereSubs[0].GetTable().Name.O)
	assert.Equal(t, 19307.30, result.WhereSubs[0].WhereSubs[0].GetCostInfo().ReadCost)
	assert.Equal(t, 659.35, result.WhereSubs[0].WhereSubs[0].GetCostInfo().EvalCost)
	assert.NotNil(t, result.WhereSubs[0].WhereSubs[0].TableAccess)
	assert.Equal(t, "orders", result.WhereSubs[0].WhereSubs[0].TableAccess.TableName)

}

func TestExplain_MixedNestedSubquery(t *testing.T) {

	// 混合嵌套：FROM子查询 + WHERE子查询（使用 test2 数据库的表）
	// Level 1: 派生表（FROM 子查询）
	// Level 2: WHERE 子查询
	// Level 3: 派生表内的 WHERE 子查询

	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "59040.18"
    },
    "nested_loop": [
      {
        "table": {
          "table_name": "<subquery3>",
          "access_type": "ALL",
          "attached_condition": "(<subquery3>.user_id is not null)",
          "materialized_from_subquery": {
            "using_temporary_table": true,
            "query_block": {
              "table": {
                "table_name": "orders",
                "access_type": "ALL",
                "possible_keys": [
                  "idx_user_id"
                ],
                "rows_examined_per_scan": 197824,
                "rows_produced_per_join": 65934,
                "filtered": "33.33",
                "cost_info": {
                  "read_cost": "13373.18",
                  "eval_cost": "6593.47",
                  "prefix_cost": "19966.65",
                  "data_read_per_join": "7M"
                },
                "used_columns": [
                  "user_id",
                  "amount"
                ],
                "attached_condition": "(test2.orders.amount > 50.00)"
              }
            }
          }
        }
      },
      {
        "table": {
          "table_name": "u",
          "access_type": "eq_ref",
          "possible_keys": [
            "PRIMARY",
            "idx_city"
          ],
          "key": "PRIMARY",
          "used_key_parts": [
            "id"
          ],
          "key_length": "8",
          "ref": [
            "<subquery3>.user_id"
          ],
          "rows_examined_per_scan": 1,
          "rows_produced_per_join": 1,
          "filtered": "100.00",
          "cost_info": {
            "read_cost": "16483.68",
            "eval_cost": "0.10",
            "prefix_cost": "56231.75",
            "data_read_per_join": "424"
          },
          "used_columns": [
            "id",
            "name",
            "city"
          ],
          "attached_condition": "(test2.u.city is not null)"
        }
      },
      {
        "table": {
          "table_name": "users",
          "access_type": "ref",
          "possible_keys": [
            "idx_age",
            "idx_city"
          ],
          "key": "idx_city",
          "used_key_parts": [
            "city"
          ],
          "key_length": "203",
          "ref": [
            "test2.u.city"
          ],
          "rows_examined_per_scan": 24956,
          "rows_produced_per_join": 1,
          "filtered": "50.00",
          "first_match": "u",
          "cost_info": {
            "read_cost": "312.75",
            "eval_cost": "0.10",
            "prefix_cost": "59040.18",
            "data_read_per_join": "424"
          },
          "used_columns": [
            "age",
            "city"
          ],
          "attached_condition": "(test2.users.age > 30)"
        }
      }
    ]
  }
}`
	query := `
		SELECT *
		FROM (
			SELECT u.id, u.name, u.city
			FROM users u
			WHERE u.id IN (
				SELECT DISTINCT user_id
				FROM orders
				WHERE amount > 50
			)
		) AS active_users
		WHERE active_users.city IN (
			SELECT DISTINCT city
			FROM users
			WHERE age > 30
		)
		LIMIT 15
	`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	//
	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 59040.18, result.GetCostInfo().QueryCost)

	assert.Len(t, result.Children, 1)
	assert.Equal(t, "active_users", result.GetNameL())

	tableU := result.Children[0]
	assert.Equal(t, "u", tableU.GetAsNameL())
	assert.Equal(t, "users", tableU.GetTable().Name.O)
	assert.Equal(t, 16483.68, tableU.GetCostInfo().ReadCost)
	assert.Equal(t, 0.10, tableU.GetCostInfo().EvalCost)
	assert.NotNil(t, tableU.TableAccess)
	assert.Equal(t, "u", tableU.TableAccess.TableName)

	// active_users 内部的 WHERE 子查询：orders 表
	assert.Len(t, tableU.WhereSubs, 1)
	tableUO := tableU.WhereSubs[0]
	assert.Equal(t, "orders", tableUO.GetTable().Name.O)
	assert.Equal(t, 13373.18, tableUO.GetCostInfo().ReadCost)
	assert.Equal(t, 6593.47, tableUO.GetCostInfo().EvalCost)
	assert.NotNil(t, tableUO.TableAccess)
	assert.Equal(t, "orders", tableUO.TableAccess.TableName)

	// 外层的 WHERE 子查询：users 表（city 条件）
	assert.Len(t, result.WhereSubs, 1)
	assert.Equal(t, "users", result.WhereSubs[0].GetTable().Name.O)
	assert.Equal(t, 312.75, result.WhereSubs[0].GetCostInfo().ReadCost)
	assert.Equal(t, 0.10, result.WhereSubs[0].GetCostInfo().EvalCost)
	assert.NotNil(t, result.WhereSubs[0].TableAccess)
	assert.Equal(t, "users", result.WhereSubs[0].TableAccess.TableName)

}
