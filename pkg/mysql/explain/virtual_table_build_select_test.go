package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/assert"
)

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
