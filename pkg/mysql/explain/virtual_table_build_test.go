package explain

import (
	"encoding/json"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	tidbparser "github.com/pingcap/tidb/pkg/parser"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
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
