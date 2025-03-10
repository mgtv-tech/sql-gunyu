package helper

import (
	"testing"

	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
	"github.com/stretchr/testify/assert"
)

func testParseSql(t *testing.T, sql string) ast.StmtNode {
	p := parser.New()
	node, err := p.ParseOneStmt(sql, "", "")
	assert.NoError(t, err)
	assert.NotNil(t, node)
	return node
}

func TestTableWhereVisitor(t *testing.T) {

	checkSql := func(sql string, expect int) {
		node := testParseSql(t, sql)
		visitor := &TableNameWhereVisitor{}
		node.Accept(visitor)
		assert.Equal(t, expect, len(visitor.Tables))
	}

	checkSql(`SELECT * FROM t1 join t2 on t1.id = t2.id WHERE t1.email <> 'XXX'`, 2)
	checkSql(`SELECT * FROM (SELECT * FROM t1 WHERE t1.email <> 'XXX') as t1 WHERE t1.email <> 'XXX'`, 1)
	checkSql(`SELECT * FROM t1 WHERE t1.email <> 'XXX'`, 1)

	// @TODO
	checkSql(`SELECT * FROM (SELECT * FROM t1) as t1 WHERE t1.email <> 'XXX'`, 0)

}
