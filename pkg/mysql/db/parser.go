package db

import (
	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func (ac *DBContext) ParseOneStmt(sql string) (ast.StmtNode, error) {
	p := parser.New()
	return p.ParseOneStmt(sql, "", "")
}
