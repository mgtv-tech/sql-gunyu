// Package parser converts TiDB parser nodes into sql-gunyu's MySQL AST.
//
// Deprecated: this package remains exported for compatibility with existing
// low-level cost and explain APIs. Application code should use pkg/mysql Agent
// methods instead of depending on parser or AST types directly.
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
