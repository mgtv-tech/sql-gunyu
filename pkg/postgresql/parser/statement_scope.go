package parser

import pgquery "github.com/pganalyze/pg_query_go/v6"

func nativeStatement(node *pgquery.Node) any {
	if node == nil {
		return nil
	}
	switch {
	case node.GetSelectStmt() != nil:
		return node.GetSelectStmt()
	case node.GetInsertStmt() != nil:
		return node.GetInsertStmt()
	case node.GetUpdateStmt() != nil:
		return node.GetUpdateStmt()
	case node.GetDeleteStmt() != nil:
		return node.GetDeleteStmt()
	case node.GetMergeStmt() != nil:
		return node.GetMergeStmt()
	default:
		return nil
	}
}

func nativeStatementKind(node any) StatementKind {
	switch node.(type) {
	case *pgquery.SelectStmt:
		return StatementSelect
	case *pgquery.InsertStmt:
		return StatementInsert
	case *pgquery.UpdateStmt:
		return StatementUpdate
	case *pgquery.DeleteStmt:
		return StatementDelete
	case *pgquery.MergeStmt:
		return StatementMerge
	default:
		return ""
	}
}

func nativeWriteTarget(node any) *pgquery.RangeVar {
	switch statement := node.(type) {
	case *pgquery.InsertStmt:
		return statement.GetRelation()
	case *pgquery.UpdateStmt:
		return statement.GetRelation()
	case *pgquery.DeleteStmt:
		return statement.GetRelation()
	case *pgquery.MergeStmt:
		return statement.GetRelation()
	default:
		return nil
	}
}
