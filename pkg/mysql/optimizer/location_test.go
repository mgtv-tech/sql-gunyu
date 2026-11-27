package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestApplyIssueFromExprSetsOffsets(t *testing.T) {
	sql := "SELECT * FROM users WHERE age > 10"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	whereExprs := collectWhereExprs(stmt)
	if len(whereExprs) == 0 {
		t.Fatalf("expected where expressions")
	}

	issue := &Issue{Source: SourceAST}
	applyIssueFromExpr(issue, whereExprs[0], "WHERE")
	if issue.StartOffset <= 0 {
		t.Fatalf("expected StartOffset > 0, got %d", issue.StartOffset)
	}
	if issue.EndOffset <= issue.StartOffset {
		t.Fatalf("expected EndOffset > StartOffset, got start=%d end=%d", issue.StartOffset, issue.EndOffset)
	}

	populateIssueLocations(sql, []*Issue{issue})
	if issue.StartLine <= 0 || issue.StartColumn <= 0 {
		t.Fatalf("expected StartLine/StartColumn to be populated, got line=%d col=%d", issue.StartLine, issue.StartColumn)
	}
	if issue.EndLine <= 0 || issue.EndColumn <= 0 {
		t.Fatalf("expected EndLine/EndColumn to be populated, got line=%d col=%d", issue.EndLine, issue.EndColumn)
	}
}

func TestPopulateIssueLocationsSupportsZeroOffset(t *testing.T) {
	issue := &Issue{
		Source:      SourceAST,
		StartOffset: 0,
		EndOffset:   1,
	}
	populateIssueLocations("abc", []*Issue{issue})

	if issue.StartLine != 1 || issue.StartColumn != 1 {
		t.Fatalf("expected start at 1:1, got %d:%d", issue.StartLine, issue.StartColumn)
	}
	if issue.EndLine != 1 || issue.EndColumn != 2 {
		t.Fatalf("expected end at 1:2, got %d:%d", issue.EndLine, issue.EndColumn)
	}
}

func TestPopulateIssueLocationsWithMultilineSQL(t *testing.T) {
	sql := "SELECT\n  a\nFROM t"
	issue := &Issue{
		Source:      SourceAST,
		StartOffset: 9,
		EndOffset:   10,
	}
	populateIssueLocations(sql, []*Issue{issue})

	if issue.StartLine != 2 || issue.StartColumn != 3 {
		t.Fatalf("expected start at 2:3, got %d:%d", issue.StartLine, issue.StartColumn)
	}
	if issue.EndLine != 2 || issue.EndColumn != 4 {
		t.Fatalf("expected end at 2:4, got %d:%d", issue.EndLine, issue.EndColumn)
	}
}
