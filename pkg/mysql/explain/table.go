package explain

import (
	"github.com/pingcap/tidb/pkg/parser/ast"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

type SQLAbstractTable struct {
	// 指向父节点
	//top          *SQLAbstractTable

	astTableName *ast.TableName
	asName       string

	node      ast.StmtNode
	limit     *ast.Limit
	fields    *ast.FieldList
	joinOn    *ast.OnCondition
	using     []*ast.ColumnName
	ords      *ast.OrderByClause
	group     *ast.GroupByClause
	whereExpr ast.ExprNode

	subTables       []*SQLAbstractTable // 存放虚拟子表，可能是join或者union的子节点
	fieldsSubTables []*SQLAbstractTable
	whereSubs       []*SQLAbstractTable // where子查询，如果有子查询

	fieldCols    tableExprSelFieldColExprs
	joinOnCols   tableExprColExprSet
	usingCols    tableExprColExprSet
	ordsCols     tableExprColExprSet
	groupCols    tableExprColExprSet
	whereExprDNF tableExprColExprDNF

	tableAccess *ExplainTableAccess
	cost        *ExplainCostInfo // explain中的cost
	tableInfo   *db.TableInfo

	checkHint      bool
	lowerTableName bool
	pushdownExpr   bool
}

func (table *SQLAbstractTable) process() {
	table.parse()
	table.pullFields()
	table.pushdown()
	table.projection()
}

func (table *SQLAbstractTable) parse() {
	table.whereExprDNF = tableExprColExprToDNF(table.parseWhereExpr(table.whereExpr))

	// group by
	for _, item := range table.group.Items {
		col := helper.ToColumnName(item.Expr)
		if col != nil {
			table.groupCols.add(table.newTableExprCol(col, tableExprColOpTypeGroup))
		}
	}

	// orders
	for _, item := range table.ords.Items {
		col := helper.ToColumnName(item.Expr)
		if col != nil {
			tp := util.Ternary(item.Desc, tableExprColOpTypeOrderDesc, tableExprColOpTypeOrder)
			table.ordsCols.add(table.newTableExprCol(col, tp))
		}
	}

	// JOIN ON
	if table.joinOn != nil {
		visit := &helper.ColumnVisitor{}
		table.joinOn.Accept(visit)
		for _, col := range visit.Columns {
			tableCol := table.newTableExprCol(col, tableExprColOpTypeEqual)
			if tableCol != nil {
				table.joinOnCols.add(tableCol)
			}
		}
	}

	// JOIN USING
	for _, using := range table.using {
		tableCol := table.newTableExprCol(using, tableExprColOpTypeJoin)
		if tableCol != nil {
			table.usingCols.add(tableCol)
		}
	}

	// fields
	// can't be pushed down if there is window function
	if table.fields != nil {
		for _, field := range table.fields.Fields {
			table.fieldCols.addField(field)
			if table.pushdownExpr {
				v := &helper.WindowFuncVisitor{Handle: func(winFunc *ast.WindowFuncExpr) bool {
					table.pushdownExpr = false
					return true
				}}
				table.fields.Accept(v)
			}
		}
	}

	switch stmt := table.node.(type) {
	case *ast.SelectStmt:
		if stmt.Distinct {
			table.pushdownExpr = false
		}
	case *ast.DeleteStmt:
	case *ast.UpdateStmt:
	case *ast.InsertStmt:
	case *ast.SetOprStmt:
		table.pushdownExpr = false
		for _, sub := range table.subTables {
			sub.pushdownExpr = false
		}
	}

	// having
	// having is post-aggregation filtering, can't be pushed down

	if table.limit != nil || table.ords != nil || table.group != nil {
		table.pushdownExpr = false
	}

	for _, sub := range table.subTables {
		sub.parse()
	}
	for _, sub := range table.whereSubs {
		sub.parse()
		sub.pushdownExpr = false
	}
	for _, sub := range table.fieldsSubTables {
		sub.parse()
		sub.pushdownExpr = false
	}
}
