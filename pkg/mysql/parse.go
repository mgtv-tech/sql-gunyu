package mysql

import (
	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func parseOneStmt(sql string) (ast.StmtNode, error) {
	p := parser.New()
	return p.ParseOneStmt(sql, "", "")
}

func parseOneStmtWithCharset(sql string, charset, collation string) (ast.StmtNode, error) {
	p := parser.New()
	return p.ParseOneStmt(sql, charset, collation)
}
