package helper

import (
	"testing"

	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
	"github.com/stretchr/testify/assert"
)

func testParseSQL(t *testing.T, sql string) ast.StmtNode {
	p := parser.New()
	node, err := p.ParseOneStmt(sql, "", "")
	assert.NoError(t, err)
	assert.NotNil(t, node)
	return node
}

func TestTableWhereVisitor(t *testing.T) {

	checkSQL := func(sql string, expect int) {
		node := testParseSQL(t, sql)
		visitor := &TableNameWhereVisitor{}
		node.Accept(visitor)
		assert.Equal(t, expect, len(visitor.Tables))
	}

	checkSQL(`SELECT * FROM t1 join t2 on t1.id = t2.id WHERE t1.email <> 'XXX'`, 2)
	checkSQL(`SELECT * FROM (SELECT * FROM t1 WHERE t1.email <> 'XXX') as t1 WHERE t1.email <> 'XXX'`, 1)
	checkSQL(`SELECT * FROM t1 WHERE t1.email <> 'XXX'`, 1)

	// @TODO
	checkSQL(`SELECT * FROM (SELECT * FROM t1) as t1 WHERE t1.email <> 'XXX'`, 0)

}
