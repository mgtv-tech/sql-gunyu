package explain

import (
	"encoding/json"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	tidbparser "github.com/pingcap/tidb/pkg/parser"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
	"github.com/stretchr/testify/assert"
)

func parseExplainJSON(t *testing.T, explainJson string) ExplainResult {
	result := ExplainJsonResult{}
	if err := json.Unmarshal([]byte(explainJson), &result); err != nil {
		t.Fatalf("Failed to parse EXPLAIN JSON: %v\nJSON: %s", err, explainJson)
	}

	result2 := convertToQueryBlock(result.QueryBlock)
	return ExplainResult{QueryBlock: result2}
}

// testParseSQLToNode 解析 SQL 语句
func testParseSQLToNode(t *testing.T, query string) parser.StmtNode {
	p := tidbparser.New()
	stmts, _, err := p.Parse(query, "", "")
	if err != nil {
		t.Fatalf("Failed to parse SQL: %v\nQuery: %s", err, query)
	}
	if len(stmts) == 0 {
		t.Fatalf("No statement parsed from query: %s", query)
	}
	return parser.ConvertTiDBStmtToCustom(stmts[0])
}

func testAnalyzeExplainToVirtualTable(selectStmt parser.StmtNode, explainResult ExplainResult) (*VirtualTable, error) {

	mockColumnProvider := newMockColumnProvider()
	result, err := AnalyzeExplainToVirtualTable(selectStmt, explainResult, mockColumnProvider)
	return result, err

}

func TestExplain_SimpleSelect(t *testing.T) {

	query := "SELECT * FROM users WHERE id = 1"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "1.00"
    },
    "table": {
      "table_name": "users",
      "access_type": "const",
      "possible_keys": [
        "PRIMARY"
      ],
      "key": "PRIMARY",
      "used_key_parts": [
        "id"
      ],
      "key_length": "8",
      "ref": [
        "const"
      ],
      "rows_examined_per_scan": 1,
      "rows_produced_per_join": 1,
      "filtered": "100.00",
      "cost_info": {
        "read_cost": "0.00",
        "eval_cost": "0.10",
        "prefix_cost": "0.00",
        "data_read_per_join": "424"
      },
      "used_columns": [
        "id",
        "name",
        "age",
        "city",
        "created_at"
      ]
    }
  }
}`

	// 获取真实的 EXPLAIN 结果
	explainResult := parseExplainJSON(t, explainJson)

	// 解析 SQL
	stmt := testParseSQLToNode(t, query)
	selectStmt, ok := stmt.(*parser.SelectStmt)
	if !ok {
		t.Fatalf("Expected SelectStmt, got %T", stmt)
	}

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	// where
	assert.Len(t, result.WhereDNF.Conjuncts, 1)

	// fields
	assert.True(t, len(result.SelectFields.fields) > 1)

	assert.Equal(t, 1.00, result.GetCostInfo().QueryCost)
	assert.Equal(t, "users", result.GetNameL())
	assert.Equal(t, 0.10, result.GetCostInfo().EvalCost)
}

func TestExplain_SelectWithIndex(t *testing.T) {

	query := "SELECT * FROM users WHERE age = 25"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "388.50"
    },
    "table": {
      "table_name": "users",
      "access_type": "ref",
      "possible_keys": [
        "idx_age"
      ],
      "key": "idx_age",
      "used_key_parts": [
        "age"
      ],
      "key_length": "5",
      "ref": [
        "const"
      ],
      "rows_examined_per_scan": 1110,
      "rows_produced_per_join": 1110,
      "filtered": "100.00",
      "cost_info": {
        "read_cost": "277.50",
        "eval_cost": "111.00",
        "prefix_cost": "388.50",
        "data_read_per_join": "459K"
      },
      "used_columns": [
        "id",
        "name",
        "age",
        "city",
        "created_at"
      ]
    }
  }
}`

	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 388.50, result.GetCostInfo().QueryCost)
	assert.Equal(t, "users", result.GetNameL())
	assert.Equal(t, 111.00, result.GetCostInfo().EvalCost)
}

func TestExplain_JoinQuery(t *testing.T) {

	query := "SELECT u.name, o.amount FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age > 25 LIMIT 10"
	explainJson := `{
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
          "index_condition": "(test2.u.age > 25)",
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
}`

	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 62636.14, result.GetCostInfo().QueryCost)

	// subTables
	assert.NotNil(t, result.IsJoin())
	assert.Len(t, result.Children, 2)
	assert.Equal(t, "u", result.Children[0].GetNameL())
	assert.NotNil(t, result.Children[0].TableAccess)
	assert.Equal(t, "u", result.Children[0].TableAccess.TableName)

	assert.Equal(t, "o", result.Children[1].GetNameL())
	assert.NotNil(t, result.Children[1].TableAccess)
	assert.Equal(t, "o", result.Children[1].TableAccess.TableName)
	// Check cost if available (may be nil depending on explain format)
	if result.Children[0].GetCostInfo() != nil {
		assert.Equal(t, 17469.81, result.Children[0].GetCostInfo().ReadCost)
	}
	if result.Children[1].GetCostInfo() != nil {
		assert.Equal(t, 28696.45, result.Children[1].GetCostInfo().ReadCost)
	}

}

func TestExplain_SubqueryInWhere(t *testing.T) {

	query := "SELECT * FROM users WHERE id IN (SELECT user_id FROM orders WHERE amount > 100) LIMIT 10"
	explainJson := `{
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
            "name",
            "age",
            "city",
            "created_at"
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
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 46630.77, result.GetCostInfo().QueryCost)
	assert.Equal(t, 104.25, result.GetCostInfo().ReadCost)
	assert.Equal(t, "users", result.GetNameL())
	assert.NotNil(t, result.TableAccess)
	assert.Equal(t, "users", result.TableAccess.TableName)

	assert.Len(t, result.WhereSubs, 1)
	assert.Equal(t, "orders", result.WhereSubs[0].GetTable().Name.O)
	assert.Equal(t, 13373.18, result.WhereSubs[0].GetCostInfo().ReadCost)
	assert.Equal(t, 6593.47, result.WhereSubs[0].GetCostInfo().EvalCost)
	assert.NotNil(t, result.WhereSubs[0].TableAccess)
	assert.Equal(t, "orders", result.WhereSubs[0].TableAccess.TableName)
}

func TestExplain_ExistsSubquery(t *testing.T) {

	query := "SELECT * FROM users u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id = u.id) LIMIT 10"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "58068.38"
    },
    "nested_loop": [
      {
        "table": {
          "table_name": "u",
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
            "name",
            "age",
            "city",
            "created_at"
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
          "rows_produced_per_join": 99827,
          "filtered": "100.00",
          "using_index": true,
          "first_match": "u",
          "cost_info": {
            "read_cost": "25024.05",
            "eval_cost": "9982.70",
            "prefix_cost": "58068.39",
            "data_read_per_join": "10M"
          },
          "used_columns": [
            "user_id"
          ]
        }
      }
    ]
  }
}`

	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 58068.38, result.GetCostInfo().QueryCost)
	assert.Equal(t, 104.25, result.GetCostInfo().ReadCost)
	assert.Equal(t, "users", result.RealName.L)
	assert.Equal(t, "u", result.Name.L)
	assert.NotNil(t, result.TableAccess)
	assert.Equal(t, "u", result.TableAccess.TableName)

	// whereSubs
	assert.Len(t, result.WhereSubs, 1)
	assert.Equal(t, "orders", result.WhereSubs[0].RealName.L)
	assert.Equal(t, "o", result.WhereSubs[0].Name.L)
	assert.NotNil(t, result.WhereSubs[0].TableAccess)
	assert.Equal(t, "o", result.WhereSubs[0].TableAccess.TableName)
	assert.Equal(t, 25024.05, result.WhereSubs[0].GetCostInfo().ReadCost)
	assert.Equal(t, 9982.70, result.WhereSubs[0].GetCostInfo().EvalCost)

}

func TestExplain_OrderBy(t *testing.T) {

	query := "SELECT * FROM users ORDER BY age DESC LIMIT 10"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "10086.95"
    },
    "ordering_operation": {
      "using_filesort": false,
      "table": {
        "table_name": "users",
        "access_type": "index",
        "key": "idx_age",
        "used_key_parts": [
          "age"
        ],
        "key_length": "5",
        "rows_examined_per_scan": 10,
        "rows_produced_per_join": 99827,
        "filtered": "100.00",
        "backward_index_scan": true,
        "cost_info": {
          "read_cost": "104.25",
          "eval_cost": "9982.70",
          "prefix_cost": "10086.95",
          "data_read_per_join": "40M"
        },
        "used_columns": [
          "id",
          "name",
          "age",
          "city",
          "created_at"
        ]
      }
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 10086.95, result.GetCostInfo().QueryCost)
	assert.Equal(t, 104.25, result.GetCostInfo().ReadCost)
	assert.Equal(t, "users", result.GetNameL())
	assert.NotNil(t, result.TableAccess)
	assert.Equal(t, "users", result.TableAccess.TableName)

}

func TestExplain_GroupByWithHaving(t *testing.T) {

	query := "SELECT city, COUNT(*) as cnt FROM users GROUP BY city HAVING cnt > 10"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "10086.95"
    },
    "grouping_operation": {
      "using_filesort": false,
      "table": {
        "table_name": "users",
        "access_type": "index",
        "possible_keys": [
          "idx_city"
        ],
        "key": "idx_city",
        "used_key_parts": [
          "city"
        ],
        "key_length": "203",
        "rows_examined_per_scan": 99827,
        "rows_produced_per_join": 99827,
        "filtered": "100.00",
        "using_index": true,
        "cost_info": {
          "read_cost": "104.25",
          "eval_cost": "9982.70",
          "prefix_cost": "10086.95",
          "data_read_per_join": "40M"
        },
        "used_columns": [
          "id",
          "city"
        ]
      }
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 10086.95, result.GetCostInfo().QueryCost)
	assert.Equal(t, 104.25, result.GetCostInfo().ReadCost)
	assert.Equal(t, "users", result.GetNameL())
	assert.NotNil(t, result.TableAccess)
	assert.Equal(t, "users", result.TableAccess.TableName)
	assert.True(t, result.HasGroupBy())

}

func TestExplain_Distinct(t *testing.T) {

	query := "SELECT DISTINCT city FROM users"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "3.25"
    },
    "duplicates_removal": {
      "using_filesort": false,
      "table": {
        "table_name": "users",
        "access_type": "range",
        "possible_keys": [
          "idx_city"
        ],
        "key": "idx_city",
        "used_key_parts": [
          "city"
        ],
        "key_length": "203",
        "rows_examined_per_scan": 5,
        "rows_produced_per_join": 5,
        "filtered": "100.00",
        "using_index_for_group_by": true,
        "cost_info": {
          "read_cost": "2.75",
          "eval_cost": "0.50",
          "prefix_cost": "3.25",
          "data_read_per_join": "2K"
        },
        "used_columns": [
          "id",
          "city"
        ]
      }
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 3.25, result.GetCostInfo().QueryCost)
	assert.Equal(t, 2.75, result.GetCostInfo().ReadCost)
	assert.Equal(t, "users", result.GetNameL())
	assert.NotNil(t, result.TableAccess)
	assert.Equal(t, "users", result.TableAccess.TableName)
}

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

func TestExplain_DeleteStatement(t *testing.T) {

	// 注意：我们只是 EXPLAIN，不会真正执行删除
	query := "DELETE FROM logs WHERE id = 999999999"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "table": {
      "delete": true,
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
      "ref": [
        "const"
      ],
      "rows_examined_per_scan": 1,
      "filtered": "100.00",
      "attached_condition": "(test2.logs.id = 999999999)"
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	deleteStmt, ok := stmt.(*parser.DeleteStmt)
	if !ok {
		t.Fatalf("Expected DeleteStmt, got %T", stmt)
	}

	result, err := testAnalyzeExplainToVirtualTable(deleteStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, "logs", result.GetNameL())
	assert.NotNil(t, result.WhereExpr)
	assert.NotNil(t, result.TableAccess)
	assert.Equal(t, "logs", result.TableAccess.TableName)
}

func TestExplain_UpdateStatement(t *testing.T) {

	// 注意：我们只是 EXPLAIN，不会真正执行更新
	query := "UPDATE users SET name = 'test' WHERE id = 999999999"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "table": {
      "update": true,
      "table_name": "users",
      "access_type": "range",
      "possible_keys": [
        "PRIMARY"
      ],
      "key": "PRIMARY",
      "used_key_parts": [
        "id"
      ],
      "key_length": "8",
      "ref": [
        "const"
      ],
      "rows_examined_per_scan": 1,
      "filtered": "100.00",
      "attached_condition": "(test2.users.id = 999999999)"
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	updateStmt, ok := stmt.(*parser.UpdateStmt)
	if !ok {
		t.Fatalf("Expected UpdateStmt, got %T", stmt)
	}

	result, err := testAnalyzeExplainToVirtualTable(updateStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, "users", result.GetTable().Name.O)
	assert.NotNil(t, result.WhereExpr)
	assert.NotNil(t, result.TableAccess)
	assert.Equal(t, "users", result.TableAccess.TableName)
}

func TestExplain_InsertStatement(t *testing.T) {

	query := "INSERT INTO logs (log_text) VALUES ('test log')"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "table": {
      "insert": true,
      "table_name": "logs",
      "access_type": "ALL"
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	insertStmt, ok := stmt.(*parser.InsertStmt)
	if !ok {
		t.Fatalf("Expected InsertStmt, got %T", stmt)
	}

	result, err := testAnalyzeExplainToVirtualTable(insertStmt, explainResult)
	assert.Nil(t, err)
	assert.Equal(t, "logs", result.GetTable().Name.O)
	assert.NotNil(t, result.TableAccess)
	assert.Equal(t, "logs", result.TableAccess.TableName)
}

func TestExplain_Join(t *testing.T) {

	query := `
		SELECT u.name, o.amount, o.status
		FROM users u
		JOIN orders o ON u.id = o.user_id
		WHERE u.age > 25 AND o.amount > 100
		ORDER BY o.amount DESC
		LIMIT 10
	`
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "43043.81"
    },
    "ordering_operation": {
      "using_filesort": true,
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
              "amount",
              "status"
            ],
            "attached_condition": "((test2.o.amount > 100.00) and (test2.o.user_id is not null))"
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
            "attached_condition": "(test2.u.age > 25)"
          }
        }
      ]
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	// cost
	assert.Equal(t, 43043.81, result.GetCostInfo().QueryCost)
	assert.Equal(t, float64(0), result.GetCostInfo().PrefixCost)

	// subTables
	assert.True(t, result.HasOrderBy())
	assert.True(t, result.IsJoin())
	assert.Equal(t, "u", result.Children[0].GetAsNameL())
	assert.Equal(t, 16483.68, result.Children[0].GetCostInfo().ReadCost)
	assert.Equal(t, 3296.70, result.Children[0].GetCostInfo().EvalCost)
	assert.NotNil(t, result.Children[0].TableAccess)
	assert.Equal(t, "u", result.Children[0].TableAccess.TableName)

	assert.Equal(t, "o", result.Children[1].GetAsNameL())
	assert.Equal(t, 13373.18, result.Children[1].GetCostInfo().ReadCost)
	assert.NotNil(t, result.Children[1].TableAccess)
	assert.Equal(t, "o", result.Children[1].TableAccess.TableName)

}

func TestExplain_IndexMerge(t *testing.T) {

	query := "SELECT * FROM users FORCE INDEX (idx_age, idx_city) WHERE age = 25 OR city = 'Beijing';"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "40296.53"
    },
    "table": {
      "table_name": "users",
      "access_type": "index_merge",
      "possible_keys": [
        "idx_age",
        "idx_city_age"
      ],
      "key": "sort_union(idx_age,idx_city_age)",
      "key_length": "5,203",
      "rows_examined_per_scan": 42060,
      "rows_produced_per_join": 42060,
      "filtered": "100.00",
      "cost_info": {
        "read_cost": "36090.53",
        "eval_cost": "4206.00",
        "prefix_cost": "40296.53",
        "data_read_per_join": "17M"
      },
      "used_columns": [
        "id",
        "name",
        "age",
        "city",
        "created_at"
      ],
      "attached_condition": "((test2.users.age = 25) or (test2.users.city = 'Beijing'))"
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	//cost
	assert.Equal(t, "users", result.GetTable().Name.O)
	assert.Equal(t, 40296.53, result.GetCostInfo().QueryCost)
	assert.Equal(t, 40296.53, result.GetCostInfo().PrefixCost)
	assert.Equal(t, 36090.53, result.GetCostInfo().ReadCost)

}

func TestExplain_DerivedTable(t *testing.T) {

	query := "SELECT * FROM (SELECT id, name, age FROM users WHERE age > 30) AS active_users WHERE active_users.age < 50"
	explainJson := `{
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
      "rows_produced_per_join": 35924,
      "filtered": "35.99",
      "cost_info": {
        "read_cost": "6494.55",
        "eval_cost": "3592.40",
        "prefix_cost": "10086.95",
        "data_read_per_join": "14M"
      },
      "used_columns": [
        "id",
        "name",
        "age"
      ],
      "attached_condition": "((test2.users.age < 50) and (test2.users.age > 30))"
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	//cost
	assert.Equal(t, 10086.95, result.GetCostInfo().QueryCost)
	assert.Equal(t, 0.0, result.GetCostInfo().PrefixCost)

	// subTables
	assert.Len(t, result.Children, 1)

	assert.Equal(t, "users", result.Children[0].GetTable().Name.O)
	assert.Equal(t, 10086.95, result.Children[0].GetCostInfo().QueryCost)
	assert.Equal(t, 6494.55, result.Children[0].GetCostInfo().ReadCost)
	assert.NotNil(t, result.Children[0].TableAccess)
	assert.Equal(t, "users", result.Children[0].TableAccess.TableName)

}

func TestExplain_AggregateFunction(t *testing.T) {

	query := "SELECT city, COUNT(*) as cnt, AVG(age) as avg_age FROM users GROUP BY city ORDER BY cnt DESC"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "10086.95"
    },
    "ordering_operation": {
      "using_temporary_table": true,
      "using_filesort": true,
      "grouping_operation": {
        "using_filesort": false,
        "table": {
          "table_name": "users",
          "access_type": "index",
          "possible_keys": [
            "idx_city"
          ],
          "key": "idx_city",
          "used_key_parts": [
            "city"
          ],
          "key_length": "203",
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
            "age",
            "city"
          ]
        }
      }
    }
  }
}`
	explainResult := parseExplainJSON(t, explainJson)
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, "users", result.GetTable().Name.O)
	assert.Equal(t, 10086.95, result.GetCostInfo().QueryCost)
	assert.Equal(t, 104.25, result.GetCostInfo().ReadCost)
	assert.Equal(t, 10086.95, result.GetCostInfo().PrefixCost)
	assert.NotNil(t, result.TableAccess)
	assert.Equal(t, "users", result.TableAccess.TableName)
	assert.True(t, result.HasOrderBy())
	assert.True(t, result.HasGroupBy())

}

// ==============================================================================
// 边界条件和错误处理测试
// ==============================================================================

func TestExplain_LargeJoin(t *testing.T) {

	query := `
		SELECT u.name, COUNT(o.id) as order_count, SUM(o.amount) as total_amount
		FROM users u
		LEFT JOIN orders o ON u.id = o.user_id
		WHERE u.age BETWEEN 20 AND 50
		GROUP BY u.id, u.name
		HAVING order_count > 0
		ORDER BY total_amount DESC
		LIMIT 100
	`
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "50261.98"
    },
    "ordering_operation": {
      "using_filesort": true,
      "grouping_operation": {
        "using_temporary_table": true,
        "using_filesort": false,
        "nested_loop": [
          {
            "table": {
              "table_name": "u",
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
              "attached_condition": "(test2.u.age between 20 and 50)"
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
                "prefix_cost": "50261.98",
                "data_read_per_join": "12M"
              },
              "used_columns": [
                "id",
                "user_id",
                "amount"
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

	result, err := testAnalyzeExplainToVirtualTable(selectStmt, explainResult)
	assert.Nil(t, err)

	assert.Equal(t, 50261.98, result.GetCostInfo().QueryCost)
	assert.True(t, result.IsJoin())
	assert.True(t, result.HasGroupBy())
	assert.True(t, result.HasOrderBy())

	// subTables
	assert.Len(t, result.Children, 2)
	assert.Equal(t, "u", result.Children[0].GetAsNameL())
	assert.Equal(t, 5095.65, result.Children[0].GetCostInfo().ReadCost)
	assert.NotNil(t, result.Children[0].TableAccess)
	assert.Equal(t, "u", result.Children[0].TableAccess.TableName)

	assert.Equal(t, "o", result.Children[1].GetAsNameL())
	assert.Equal(t, 28696.45, result.Children[1].GetCostInfo().ReadCost)
	assert.NotNil(t, result.Children[1].TableAccess)
	assert.Equal(t, "o", result.Children[1].TableAccess.TableName)

}

// ==============================================================================
// 多层嵌套子查询测试
// ==============================================================================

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
	assert.Nil(t, err)

	// ============================================
	// 验证主查询结构
	// ============================================
	assert.Len(t, result.Children, 1)
	//assert.Equal(t, 1732616661.98, result.GetCostInfo().QueryCost)
	//assert.Equal(t, 32967.00, result.GetCostInfo().SortCost)

	derived := result
	assert.Equal(t, "derived", derived.GetNameL())
	assert.NotNil(t, derived.TableAccess)
	assert.NotNil(t, derived.WhereExpr)
	assert.Equal(t, 13774.61, derived.GetCostInfo().ReadCost)
	assert.Equal(t, 54860.55, derived.GetCostInfo().PrefixCost)
	assert.Len(t, derived.Children, 1)

	fromJoin := derived.Children[0]
	assert.True(t, fromJoin.IsJoin())
	assert.True(t, fromJoin.HasGroupBy())

	assert.Equal(t, "u", fromJoin.Children[0].GetAsNameL())
	assert.Equal(t, 16483.68, fromJoin.Children[0].GetCostInfo().ReadCost)
	assert.Equal(t, 3296.70, fromJoin.Children[0].GetCostInfo().EvalCost)
	assert.NotNil(t, fromJoin.Children[0].TableAccess)
	assert.Equal(t, "u", fromJoin.Children[0].TableAccess.TableName)
	assert.Equal(t, "o", fromJoin.Children[1].GetAsNameL())
	assert.Equal(t, 13373.18, fromJoin.Children[1].GetCostInfo().ReadCost)
	assert.Equal(t, 6593.47, fromJoin.Children[1].GetCostInfo().EvalCost)
	assert.NotNil(t, fromJoin.Children[1].TableAccess)
	assert.Equal(t, "o", fromJoin.Children[1].TableAccess.TableName)

	// whereSubs
	assert.Len(t, result.WhereSubs, 1)
	assert.Equal(t, "l", result.WhereSubs[0].GetAsNameL())
	assert.Equal(t, 1732583694.98, result.WhereSubs[0].GetCostInfo().PrefixCost)
	assert.Equal(t, 821793846.15, result.WhereSubs[0].GetCostInfo().ReadCost)
	assert.Equal(t, 3296.70, result.WhereSubs[0].GetCostInfo().EvalCost)
	assert.NotNil(t, result.WhereSubs[0].TableAccess)
	assert.Equal(t, "l", result.WhereSubs[0].TableAccess.TableName)

	assert.Len(t, result.WhereSubs[0].WhereSubs, 1)
	assert.Equal(t, "o3", result.WhereSubs[0].WhereSubs[0].GetAsNameL())
	assert.Equal(t, 35576.09, result.WhereSubs[0].WhereSubs[0].GetCostInfo().PrefixCost)
	assert.Equal(t, 4131.92, result.WhereSubs[0].WhereSubs[0].GetCostInfo().ReadCost)
	assert.NotNil(t, result.WhereSubs[0].WhereSubs[0].TableAccess)
	assert.Equal(t, "o3", result.WhereSubs[0].WhereSubs[0].TableAccess.TableName)

	// logs
	assert.Len(t, result.WhereSubs[0].WhereSubs[0].WhereSubs, 1)
	assert.Equal(t, "logs", result.WhereSubs[0].WhereSubs[0].WhereSubs[0].GetTable().Name.O)
	assert.Equal(t, 28138.64, result.WhereSubs[0].WhereSubs[0].WhereSubs[0].GetCostInfo().ReadCost)
	assert.Equal(t, 29791.41, result.WhereSubs[0].WhereSubs[0].WhereSubs[0].GetCostInfo().PrefixCost)
	assert.NotNil(t, result.WhereSubs[0].WhereSubs[0].WhereSubs[0].TableAccess)
	assert.Equal(t, "logs", result.WhereSubs[0].WhereSubs[0].WhereSubs[0].TableAccess.TableName)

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
