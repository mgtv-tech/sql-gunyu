package parser

import (
	"errors"
	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// ParseAnalysis parses query/DML or governance DDL once. Exactly one result is
// non-nil on success; statement kind is determined from the native AST.
func ParseAnalysis(sql string) (*Statement, *DDLStatement, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, nil, &SyntaxError{Cause: err}
	}
	if len(tree.GetStmts()) != 1 {
		return nil, nil, &MultipleStatementsError{Count: len(tree.GetStmts())}
	}
	raw := tree.GetStmts()[0]
	if raw == nil || raw.GetStmt() == nil {
		return nil, nil, &UnsupportedStatementError{NodeType: "EMPTY"}
	}
	if parameter := firstParamRef(raw.GetStmt(), sql); parameter != nil {
		return nil, nil, parameter
	}
	statement, err := convertStatement(sql, raw)
	if err == nil {
		return statement, nil, nil
	}
	var unsupported *UnsupportedStatementError
	if !errors.As(err, &unsupported) {
		return nil, nil, err
	}
	ddl, err := parseOneDDL(sql, raw)
	return nil, ddl, err
}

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
