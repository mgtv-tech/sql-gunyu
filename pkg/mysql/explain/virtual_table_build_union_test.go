package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/assert"
)

func TestExplain_UnionQuery(t *testing.T) {

	query := "SELECT id, name FROM users WHERE age < 20 UNION SELECT id, name FROM users WHERE age > 60"
	explainJson := `{
  "query_block": {
    "union_result": {
      "using_temporary_table": true,
      "select_id": 3,
      "table_name": "<union1,2>",
      "access_type": "ALL",
      "query_specifications": [
        {
          "dependent": false,
          "cacheable": true,
          "query_block": {
            "select_id": 1,
            "cost_info": {
              "query_cost": "10086.95"
            },
            "table": {
              "table_name": "users",
              "access_type": "ALL",
              "possible_keys": [
                "idx_age"
              ],
              "rows_examined_per_scan": 99827,
              "rows_produced_per_join": 47130,
              "filtered": "47.21",
              "cost_info": {
                "read_cost": "5373.95",
                "eval_cost": "4713.00",
                "prefix_cost": "10086.95",
                "data_read_per_join": "19M"
              },
              "used_columns": [
                "id",
                "name",
                "age"
              ],
              "attached_condition": "(test2.users.age < 20)"
            }
          }
        },
        {
          "dependent": false,
          "cacheable": true,
          "query_block": {
            "select_id": 2,
            "cost_info": {
              "query_cost": "10086.95"
            },
            "table": {
              "table_name": "users",
              "access_type": "ALL",
              "possible_keys": [
                "idx_age"
              ],
              "rows_examined_per_scan": 99827,
              "rows_produced_per_join": 49913,
              "filtered": "50.00",
              "cost_info": {
                "read_cost": "5095.65",
                "eval_cost": "4991.30",
                "prefix_cost": "10086.95",
                "data_read_per_join": "20M"
              },
              "used_columns": [
                "id",
                "name",
                "age"
              ],
              "attached_condition": "(test2.users.age > 60)"
            }
          }
        }
      ]
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	setOprStmt, ok := stmt.(*parser.SetOprStmt)
	if !ok {
		t.Fatalf("Expected SetOprStmt, got %T", stmt)
	}

	result, err := testAnalyzeExplainToVirtualTable(setOprStmt, explainResult)
	assert.Nil(t, err)

	// subTables
	assert.Equal(t, 10086.95, result.Children[0].GetCostInfo().QueryCost)
	assert.Equal(t, 5373.95, result.Children[0].GetCostInfo().ReadCost)
	assert.Equal(t, 4713.00, result.Children[0].GetCostInfo().EvalCost)
	assert.Equal(t, "users", result.Children[0].GetNameL())
	assert.NotNil(t, result.Children[0].TableAccess)
	assert.Equal(t, "users", result.Children[0].TableAccess.TableName)

	assert.Equal(t, 10086.95, result.Children[1].GetCostInfo().QueryCost)
	assert.Equal(t, 5095.65, result.Children[1].GetCostInfo().ReadCost)
	assert.Equal(t, 4991.30, result.Children[1].GetCostInfo().EvalCost)
	assert.Equal(t, "users", result.Children[1].GetNameL())
	assert.NotNil(t, result.Children[1].TableAccess)
	assert.Equal(t, "users", result.Children[1].TableAccess.TableName)
}

// 解析带子查询的 UNION SQL
func TestExplain_UnionQueryWithSubquery(t *testing.T) {

	// UNION 查询：第一个 SELECT 带 EXISTS 子查询，第二个 SELECT 带 IN 子查询
	query := `
		SELECT id, name FROM users WHERE EXISTS (SELECT 1 FROM orders WHERE user_id = users.id AND amount > 100)
		UNION
		SELECT id, name FROM users WHERE id IN (SELECT user_id FROM orders WHERE status = 'completed')
	`
	explainJson := `{
  "query_block": {
    "union_result": {
      "using_temporary_table": true,
      "select_id": 5,
      "table_name": "<union1,3>",
      "access_type": "ALL",
      "query_specifications": [
        {
          "dependent": false,
          "cacheable": true,
          "query_block": {
            "select_id": 1,
            "cost_info": {
              "query_cost": "46630.77"
            },
            "nested_loop": [
              {
                "table": {
                  "table_name": "users",
                  "access_type": "ALL",
                  "possible_keys": [
                    "PRIMARY"
                  ],
                  "rows_examined_per_scan": 99827,
                  "rows_produced_per_join": 99827,
                  "filtered": "100.00",
                  "cost_info": {
                    "read_cost": "104.25",
                    "eval_cost": "9982.70",
                    "prefix_cost": "10086.95",
                    "data_read_per_join": "40M"
                  },
                  "used_columns": [
                    "id",
                    "name"
                  ]
                }
              },
              {
                "table": {
                  "table_name": "<subquery2>",
                  "access_type": "eq_ref",
                  "key": "<auto_distinct_key>",
                  "key_length": "9",
                  "ref": [
                    "test2.users.id"
                  ],
                  "rows_examined_per_scan": 1,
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
                        "attached_condition": "(test2.orders.amount > 100.00)"
                      }
                    }
                  }
                }
              }
            ]
          }
        },
        {
          "dependent": false,
          "cacheable": true,
          "query_block": {
            "select_id": 3,
            "cost_info": {
              "query_cost": "30847.97"
            },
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
                    "rows_produced_per_join": 19782,
                    "filtered": "10.00",
                    "cost_info": {
                      "read_cost": "17988.41",
                      "eval_cost": "1978.24",
                      "prefix_cost": "19966.65",
                      "data_read_per_join": "2M"
                    },
                    "used_columns": [
                      "user_id",
                      "status"
                    ],
                    "attached_condition": "((test2.orders.status = 'completed') and (test2.orders.user_id is not null))"
                  }
                },
                {
                  "table": {
                    "table_name": "users",
                    "access_type": "eq_ref",
                    "possible_keys": [
                      "PRIMARY"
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
                    "rows_produced_per_join": 19782,
                    "filtered": "100.00",
                    "cost_info": {
                      "read_cost": "4945.60",
                      "eval_cost": "1978.24",
                      "prefix_cost": "30847.97",
                      "data_read_per_join": "7M"
                    },
                    "used_columns": [
                      "id",
                      "name"
                    ]
                  }
                }
              ]
            }
          }
        }
      ]
    }
  }
}`

	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	setOprStmt, ok := stmt.(*parser.SetOprStmt)
	if !ok {
		t.Fatalf("Expected SetOprStmt, got %T", stmt)
	}

	result, err := testAnalyzeExplainToVirtualTable(setOprStmt, explainResult)
	assert.Nil(t, err)

	assert.Len(t, result.Children, 2)

	// 第一个 SELECT：带 EXISTS 子查询
	firstSelect := result.Children[0]
	assert.Equal(t, "users", firstSelect.GetNameL())
	assert.Equal(t, 46630.77, firstSelect.GetCostInfo().QueryCost)
	assert.Equal(t, 104.25, firstSelect.GetCostInfo().ReadCost)
	assert.NotNil(t, firstSelect.TableAccess)
	assert.Equal(t, "users", firstSelect.TableAccess.TableName)

	// 第一个 SELECT 的 EXISTS 子查询（semi-join 优化为 first_match）
	assert.Len(t, firstSelect.WhereSubs, 1)
	assert.Equal(t, "orders", firstSelect.WhereSubs[0].GetNameL())
	assert.Equal(t, 13373.18, firstSelect.WhereSubs[0].GetCostInfo().ReadCost)
	assert.Equal(t, 6593.47, firstSelect.WhereSubs[0].GetCostInfo().EvalCost)
	assert.Equal(t, "orders", firstSelect.WhereSubs[0].TableAccess.TableName)
	assert.NotNil(t, firstSelect.WhereSubs[0].TableAccess)
	assert.Equal(t, "orders", firstSelect.WhereSubs[0].TableAccess.TableName)

	// 第二个 SELECT：带 IN 子查询
	secondSelect := result.Children[1]
	assert.Equal(t, "users", secondSelect.GetNameL())
	assert.Equal(t, 30847.97, secondSelect.GetCostInfo().QueryCost)
	assert.Equal(t, 4945.60, secondSelect.GetCostInfo().ReadCost)
	assert.NotNil(t, secondSelect.TableAccess)
	assert.Equal(t, "users", secondSelect.TableAccess.TableName)

	// 第二个 SELECT 的 IN 子查询（物化子查询）
	assert.Len(t, secondSelect.WhereSubs, 1)
	assert.Equal(t, "orders", secondSelect.WhereSubs[0].GetNameL())
	assert.Equal(t, 17988.41, secondSelect.WhereSubs[0].GetCostInfo().ReadCost)
	assert.Equal(t, 1978.24, secondSelect.WhereSubs[0].GetCostInfo().EvalCost)
	assert.NotNil(t, secondSelect.WhereSubs[0].TableAccess)
	assert.Equal(t, "orders", secondSelect.WhereSubs[0].TableAccess.TableName)
}

// 解析带 JOIN 的 UNION SQL
func TestExplain_UnionQueryWithJoin(t *testing.T) {

	query := `(SELECT u.id, u.name, o.amount FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age > 30 LIMIT 10) UNION (SELECT u.id, u.name, o.amount FROM users u JOIN orders o ON u.id = o.user_id WHERE o.amount > 500 LIMIT 10)`

	explainJson := `{
  "query_block": {
    "union_result": {
      "using_temporary_table": true,
      "select_id": 3,
      "table_name": "<union1,2>",
      "access_type": "ALL",
      "query_specifications": [
        {
          "dependent": false,
          "cacheable": true,
          "query_block": {
            "select_id": 1,
            "cost_info": {
              "query_cost": "62636.14"
            },
            "nested_loop": [
              {
                "table": {
                  "table_name": "u",
                  "access_type": "range",
                  "possible_keys": [
                    "PRIMARY",
                    "idx_age"
                  ],
                  "key": "idx_age",
                  "used_key_parts": [
                    "age"
                  ],
                  "key_length": "5",
                  "rows_examined_per_scan": 49913,
                  "rows_produced_per_join": 49913,
                  "filtered": "100.00",
                  "index_condition": "(test2.u.age > 30)",
                  "cost_info": {
                    "read_cost": "17469.81",
                    "eval_cost": "4991.30",
                    "prefix_cost": "22461.11",
                    "data_read_per_join": "20M"
                  },
                  "used_columns": [
                    "id",
                    "name",
                    "age"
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
                    "test2.u.id"
                  ],
                  "rows_examined_per_scan": 2,
                  "rows_produced_per_join": 114785,
                  "filtered": "100.00",
                  "cost_info": {
                    "read_cost": "28696.45",
                    "eval_cost": "11478.58",
                    "prefix_cost": "62636.14",
                    "data_read_per_join": "12M"
                  },
                  "used_columns": [
                    "user_id",
                    "amount"
                  ]
                }
              }
            ]
          }
        },
        {
          "dependent": false,
          "cacheable": true,
          "query_block": {
            "select_id": 2,
            "cost_info": {
              "query_cost": "43043.81"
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
                    "user_id",
                    "amount"
                  ],
                  "attached_condition": "((o.amount > 500.00) and (o.user_id is not null))"
                }
              },
              {
                "table": {
                  "table_name": "u",
                  "access_type": "eq_ref",
                  "possible_keys": [
                    "PRIMARY"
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
                  "rows_produced_per_join": 65934,
                  "filtered": "100.00",
                  "cost_info": {
                    "read_cost": "16483.68",
                    "eval_cost": "6593.47",
                    "prefix_cost": "43043.81",
                    "data_read_per_join": "26M"
                  },
                  "used_columns": [
                    "id",
                    "name"
                  ]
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

	// 解析 SQL
	stmt := testParseSQLToNode(t, query)
	setOprStmt, ok := stmt.(*parser.SetOprStmt)
	if !ok {
		t.Fatalf("Expected SetOprStmt, got %T", stmt)
	}

	//
	result, err := testAnalyzeExplainToVirtualTable(setOprStmt, explainResult)
	assert.Nil(t, err)

	// 验证 UNION 的两个子查询
	assert.Len(t, result.Children, 2)

	// 第一个 SELECT：JOIN 查询 (u.age > 30)
	firstSelect := result.Children[0]
	assert.True(t, firstSelect.IsJoin())
	assert.Len(t, firstSelect.Children, 2)
	// 第一个 UNION 子查询的 cost
	assert.Equal(t, 62636.14, firstSelect.GetCostInfo().QueryCost)

	// 验证第一个 SELECT 的 JOIN 表
	// 注意：MySQL 优化器可能会改变表的顺序
	// 使用 asName 检查别名（astTableName.Name.O 是实际表名）
	tableAliases := []string{
		firstSelect.Children[0].GetAsNameL(),
		firstSelect.Children[1].GetAsNameL(),
	}
	assert.Contains(t, tableAliases, "u")
	assert.Contains(t, tableAliases, "o")

	// 验证第一个 SELECT 中表的 cost 信息
	for _, subTable := range firstSelect.Children {
		if subTable.GetAsNameL() == "u" {
			assert.Equal(t, 17469.81, subTable.GetCostInfo().ReadCost)
			assert.Equal(t, 4991.30, subTable.GetCostInfo().EvalCost)
			assert.NotNil(t, subTable.TableAccess)
			assert.Equal(t, "u", subTable.TableAccess.TableName)
		} else if subTable.GetAsNameL() == "o" {
			assert.Equal(t, 28696.45, subTable.GetCostInfo().ReadCost)
			assert.Equal(t, 11478.58, subTable.GetCostInfo().EvalCost)
			assert.NotNil(t, subTable.TableAccess)
			assert.Equal(t, "o", subTable.TableAccess.TableName)
		}
	}

	// 第二个 SELECT：JOIN 查询 (o.amount > 500)
	secondSelect := result.Children[1]
	assert.True(t, secondSelect.IsJoin())
	assert.Len(t, secondSelect.Children, 2)
	// 第二个 UNION 子查询的 cost
	assert.Equal(t, 43043.81, secondSelect.GetCostInfo().QueryCost)

	// 验证第二个 SELECT 的 JOIN 表
	tableAliases2 := []string{
		secondSelect.Children[0].GetAsNameL(),
		secondSelect.Children[1].GetAsNameL(),
	}
	assert.Contains(t, tableAliases2, "u")
	assert.Contains(t, tableAliases2, "o")

	// 验证第二个 SELECT 中表的 cost 信息
	for _, subTable := range secondSelect.Children {
		if subTable.GetAsNameL() == "o" {
			assert.Equal(t, 13373.18, subTable.GetCostInfo().ReadCost)
			assert.Equal(t, 6593.47, subTable.GetCostInfo().EvalCost)
			assert.NotNil(t, subTable.TableAccess)
			assert.Equal(t, "o", subTable.TableAccess.TableName)
			assert.Equal(t, 13373.18, subTable.GetCostInfo().ReadCost)
		} else if subTable.GetAsNameL() == "u" {
			assert.Equal(t, 16483.68, subTable.GetCostInfo().ReadCost)
			assert.Equal(t, 6593.47, subTable.GetCostInfo().EvalCost)
			assert.NotNil(t, subTable.TableAccess)
			assert.Equal(t, "u", subTable.TableAccess.TableName)
			assert.Equal(t, 16483.68, subTable.GetCostInfo().ReadCost)
		}
	}
}

// 测试场景：两个派生表使用相同的别名 "t"，但查询不同的基表
func TestExplain_DerivedTableAliasConflict(t *testing.T) {

}

// 测试 SELECT 列表中的标量子查询
func TestExplain_SubqueryInSelectList(t *testing.T) {
	query := `
		SELECT
			u.name,
			(SELECT COUNT(*) FROM orders o WHERE o.user_id = u.id) as order_count,
			(SELECT SUM(amount) FROM orders o WHERE o.user_id = u.id) as total_amount
		FROM users u
	`
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "10086.95"
    },
    "table": {
      "table_name": "u",
      "access_type": "ALL",
      "rows_examined_per_scan": 99827,
      "rows_produced_per_join": 99827,
      "filtered": "100.00",
      "cost_info": {
        "read_cost": "104.25",
        "eval_cost": "9982.70",
        "prefix_cost": "10086.95",
        "data_read_per_join": "40M"
      },
      "used_columns": [
        "id",
        "name"
      ]
    },
    "select_list_subqueries": [
      {
        "dependent": true,
        "cacheable": false,
        "query_block": {
          "select_id": 3,
          "cost_info": {
            "query_cost": "0.80"
          },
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
              "test2.u.id"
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
              "user_id",
              "amount"
            ]
          }
        }
      },
      {
        "dependent": true,
        "cacheable": false,
        "query_block": {
          "select_id": 2,
          "cost_info": {
            "query_cost": "0.48"
          },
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
              "test2.u.id"
            ],
            "rows_examined_per_scan": 2,
            "rows_produced_per_join": 2,
            "filtered": "100.00",
            "using_index": true,
            "cost_info": {
              "read_cost": "0.25",
              "eval_cost": "0.23",
              "prefix_cost": "0.48",
              "data_read_per_join": "257"
            },
            "used_columns": [
              "user_id"
            ]
          }
        }
      }
    ]
  }
}`

	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)

	result, err := testAnalyzeExplainToVirtualTable(stmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, "u", result.GetAsNameL())
	assert.NotNil(t, result.GetTable())
	assert.Equal(t, "u", result.TableAccess.TableName)
	assert.Equal(t, "users", result.GetTable().Name.O)
	assert.Equal(t, 10086.95, result.GetCostInfo().QueryCost)
	assert.Equal(t, 104.25, result.GetCostInfo().ReadCost)
}

// 测试 UNION 子查询作为派生表
func TestExplain_UnionSubqueryAsDerivedTable(t *testing.T) {
	query := `SELECT *
FROM (
    SELECT
        id,
        user_id,
        amount,
        status,
        created_at,
        'order' AS source
    FROM orders
    WHERE status = 'paid'
    UNION ALL
    SELECT
        id,
        NULL AS user_id,
        NULL AS amount,
        NULL AS status,
        created_at,
        'log' AS source
    FROM logs
    WHERE log_text LIKE '%order%'
) AS u
WHERE u.created_at >= '2024-01-01'
ORDER BY u.created_at DESC
LIMIT 20;`

	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "1983.62"
    },
    "ordering_operation": {
      "using_filesort": true,
      "table": {
        "table_name": "u",
        "access_type": "ALL",
        "rows_examined_per_scan": 17610,
        "rows_produced_per_join": 17610,
        "filtered": "100.00",
        "cost_info": {
          "read_cost": "222.62",
          "eval_cost": "1761.00",
          "prefix_cost": "1983.62",
          "data_read_per_join": "2M"
        },
        "used_columns": [
          "id",
          "user_id",
          "amount",
          "status",
          "created_at",
          "source"
        ],
        "materialized_from_subquery": {
          "using_temporary_table": true,
          "dependent": false,
          "cacheable": true,
          "query_block": {
            "union_result": {
              "using_temporary_table": false,
              "query_specifications": [
                {
                  "dependent": false,
                  "cacheable": true,
                  "query_block": {
                    "select_id": 2,
                    "cost_info": {
                      "query_cost": "19966.65"
                    },
                    "table": {
                      "table_name": "orders",
                      "access_type": "ALL",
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
                        "status",
                        "created_at"
                      ],
                      "attached_condition": "((test2.orders.status = 'paid') and (test2.orders.created_at >= TIMESTAMP'2024-01-01 00:00:00'))"
                    }
                  }
                },
                {
                  "dependent": false,
                  "cacheable": true,
                  "query_block": {
                    "select_id": 3,
                    "cost_info": {
                      "query_cost": "30225.80"
                    },
                    "table": {
                      "table_name": "logs",
                      "access_type": "ALL",
                      "rows_examined_per_scan": 297528,
                      "rows_produced_per_join": 11017,
                      "filtered": "3.70",
                      "cost_info": {
                        "read_cost": "29124.06",
                        "eval_cost": "1101.74",
                        "prefix_cost": "30225.80",
                        "data_read_per_join": "344K"
                      },
                      "used_columns": [
                        "id",
                        "log_text",
                        "created_at"
                      ],
                      "attached_condition": "((test2.logs.log_text like '%order%') and (test2.logs.created_at >= TIMESTAMP'2024-01-01 00:00:00'))"
                    }
                  }
                }
              ]
            }
          }
        }
      }
    }
  }
}`

	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	result, err := testAnalyzeExplainToVirtualTable(stmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 1983.62, result.GetCostInfo().QueryCost)
	assert.True(t, result.HasOrderBy())

	assert.Len(t, result.Children, 1)
	assert.Equal(t, "u", result.Children[0].GetAsNameL())
	assert.NotNil(t, result.Children[0].TableAccess)
	assert.Equal(t, "u", result.Children[0].GetNameL())
	assert.Equal(t, 222.62, result.Children[0].GetCostInfo().ReadCost)

	uSubs := result.Children[0].Children
	assert.Len(t, uSubs, 2)

	// 第一个 SELECT 分支
	assert.Equal(t, 19966.65, uSubs[0].GetCostInfo().QueryCost)
	// SELECT 分支的子节点是物理表
	assert.Equal(t, "orders", uSubs[0].GetTable().Name.O)
	assert.NotNil(t, uSubs[0].TableAccess)
	assert.Equal(t, "orders", uSubs[0].TableAccess.TableName)
	assert.Equal(t, 19307.30, uSubs[0].GetCostInfo().ReadCost)

	// 第二个 SELECT 分支
	assert.Equal(t, 30225.80, uSubs[1].GetCostInfo().QueryCost)
	assert.Equal(t, "logs", uSubs[1].GetTable().Name.O)
	assert.NotNil(t, uSubs[1].TableAccess)
	assert.Equal(t, "logs", uSubs[1].TableAccess.TableName)
	assert.Equal(t, 29124.06, uSubs[1].GetCostInfo().ReadCost)

}
