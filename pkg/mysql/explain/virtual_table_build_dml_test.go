package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/assert"
)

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
