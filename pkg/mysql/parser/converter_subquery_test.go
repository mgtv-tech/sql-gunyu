package parser

import (
	"strings"
	"testing"
)

func TestConvertSubqueryExprRestoresText(t *testing.T) {
	const sqlText = "SELECT e.score FROM employees e WHERE e.score > (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department)"
	tidbStmt, err := ParseOneStmt(sqlText)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}

	stmt, ok := ConvertTiDBStmtToCustom(tidbStmt).(*SelectStmt)
	if !ok {
		t.Fatalf("converted statement type = %T, want *SelectStmt", tidbStmt)
	}
	binary, ok := stmt.Where.(*BinaryOperationExpr)
	if !ok {
		t.Fatalf("WHERE expression type = %T, want *BinaryOperationExpr", stmt.Where)
	}
	subquery, ok := binary.R.(*SubqueryExpr)
	if !ok {
		t.Fatalf("right expression type = %T, want *SubqueryExpr", binary.R)
	}
	got := strings.ReplaceAll(strings.ToLower(subquery.OriginalText()), string(rune(0x60)), "")
	if !strings.Contains(got, "select avg(e2.score)") || !strings.Contains(got, "e2.department=e.department") {
		t.Fatalf("subquery text = %q, want restored correlated subquery SQL", subquery.OriginalText())
	}
}
