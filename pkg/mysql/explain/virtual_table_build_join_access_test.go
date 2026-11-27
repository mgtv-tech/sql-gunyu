package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/assert"
)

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
