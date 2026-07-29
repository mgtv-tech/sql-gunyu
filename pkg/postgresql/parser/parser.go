package parser

import (
	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// Parse accepts exactly one PostgreSQL statement, rejects ParamRef, and
// converts the pg_query tree into the PostgreSQL-owned semantic skeleton.
func Parse(sql string) (*Statement, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, &SyntaxError{Cause: err}
	}
	if len(tree.GetStmts()) != 1 {
		return nil, &MultipleStatementsError{Count: len(tree.GetStmts())}
	}
	raw := tree.GetStmts()[0]
	if raw == nil || raw.GetStmt() == nil {
		return nil, &UnsupportedStatementError{NodeType: "EMPTY"}
	}
	if parameter := firstParamRef(raw.GetStmt(), sql); parameter != nil {
		return nil, parameter
	}
	return convertStatement(sql, raw)
}
