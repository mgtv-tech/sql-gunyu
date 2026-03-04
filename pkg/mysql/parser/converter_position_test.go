package parser

import "testing"

func TestConvertTiDBStmtToCustomPreservesOriginTextPosition(t *testing.T) {
	sql := "SELECT a FROM t WHERE a = 1"
	tidbStmt, err := ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	customStmt, ok := ConvertTiDBStmtToCustom(tidbStmt).(*SelectStmt)
	if !ok {
		t.Fatalf("expected *SelectStmt, got %T", customStmt)
	}

	if customStmt.OriginTextPosition() != 0 {
		t.Fatalf("expected stmt origin position 0, got %d", customStmt.OriginTextPosition())
	}
	if customStmt.Text() == "" {
		t.Fatalf("expected stmt text to be copied from TiDB AST")
	}

	where, ok := customStmt.Where.(*BinaryOperationExpr)
	if !ok {
		t.Fatalf("expected WHERE binary expression, got %T", customStmt.Where)
	}
	if where.OriginTextPosition() <= 0 {
		t.Fatalf("expected WHERE expression origin position > 0, got %d", where.OriginTextPosition())
	}

	lhs, ok := where.L.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("expected LHS column expression, got %T", where.L)
	}
	if lhs.OriginTextPosition() <= 0 {
		t.Fatalf("expected column origin position > 0, got %d", lhs.OriginTextPosition())
	}
}
