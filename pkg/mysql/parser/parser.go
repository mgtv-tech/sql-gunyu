package parser

import (
	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
)

func ParseOneStmt(sql string) (ast.StmtNode, error) {
	p := parser.New()
	return p.ParseOneStmt(sql, "", "")
}
