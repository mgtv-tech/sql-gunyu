package explain

import (
	"fmt"
	"log/slog"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/opcode"
	"github.com/pingcap/tidb/pkg/parser/test_driver"
)

type tableExpr interface {
	add(...tableExpr)
	empty() bool
}

// @TODO For expressions, not all cases allow index merging.
// Complex expressions may not work.
// Index merge also has certain conditions: https://dev.mysql.com/doc/refman/8.0/en/index-merge-optimization.html
// For deeply nested expressions containing OR, all paths should be traversed to calculate cost and select the optimal index.
// Also, a table may be queried in multiple places in one SQL statement with different column conditions, so conditions cannot simply be pushed down entirely.

func (table *sqlAbstractTable) parseWhereExpr(whereExpr ast.Node) tableExpr {
	if whereExpr == nil {
		return nil
	}

	switch expr := whereExpr.(type) {
	case *ast.BinaryOperationExpr:
		switch exprOp := expr.Op; exprOp {
		case opcode.EQ:
			andExpr := &tableExprAnd{}
			if l := helper.ToColumnName(expr.L); l != nil {
				andExpr.add(table.newTableExprCol(l, tableExprColOpTypeEqual))
			} else if expr.L != nil {
				andExpr.add(table.parseWhereExpr(expr.L))
			}
			if r := helper.ToColumnName(expr.R); r != nil {
				andExpr.add(table.newTableExprCol(r, tableExprColOpTypeEqual))
			} else if expr.R != nil {
				andExpr.add(table.parseWhereExpr(expr.R))
			}
			if len(andExpr.expr) == 1 {
				return andExpr.expr[0]
			}
			return andExpr
		case opcode.LT, opcode.LE, opcode.GT, opcode.GE:
			andExpr := &tableExprAnd{}
			if l := helper.ToColumnName(expr.L); l != nil {
				andExpr.add(table.newTableExprCol(l, tableExprColOpTypeRange))
			} else if expr.L != nil {
				andExpr.add(table.parseWhereExpr(expr.L))
			}
			if r := helper.ToColumnName(expr.R); r != nil {
				andExpr.add(table.newTableExprCol(r, tableExprColOpTypeRange))
			} else if expr.R != nil {
				andExpr.add(table.parseWhereExpr(expr.R))
			}
			return andExpr
		case opcode.LogicAnd, opcode.LogicOr:
			var logicExpr tableExpr
			if exprOp == opcode.LogicAnd {
				logicExpr = &tableExprAnd{}
			} else {
				logicExpr = &tableExprOr{}
			}
			logicExpr.add(table.parseWhereExpr(expr.L))
			logicExpr.add(table.parseWhereExpr(expr.R))
			return logicExpr
		}
	case *ast.ParenthesesExpr:
		return table.parseWhereExpr(expr.Expr)
	case *ast.PatternInExpr:
		if !expr.Not {
			exprCol := helper.ToColumnName(expr.Expr)

			if expr.Sel != nil {
				table.parseWhereExpr(expr.Sel)
			}
			if exprCol != nil {
				return table.newTableExprCol(exprCol, tableExprColOpTypeEqual)
			}
		}
		return nil
	case *ast.BetweenExpr:
		if !expr.Not {
			exprCol := helper.ToColumnName(expr.Expr)
			if exprCol != nil {
				return table.newTableExprCol(exprCol, tableExprColOpTypeRange)
			}
		}
		return nil
	case *ast.PatternLikeOrIlikeExpr:
		if !expr.Not {
			exprCol := helper.ToColumnName(expr.Expr)
			if exprCol != nil {
				val, ok := expr.Pattern.(*test_driver.ValueExpr)
				if ok && (val.Datum.Kind() == test_driver.KindString || val.Datum.Kind() == test_driver.KindBytes) {
					data := val.Datum.GetBytes()
					// Prefix matching
					if len(data) > 0 && data[0] != '%' && data[0] != '_' {
						return table.newTableExprCol(exprCol, tableExprColOpTypeRange)
					}
				}
			}
		}
		return nil
	}

	return nil
}

type tableExprColOpType int

const (
	tableExprColOpTypeEqual tableExprColOpType = 1 << iota
	tableExprColOpTypeJoin
	tableExprColOpTypeRange
	tableExprColOpTypeGroup
	tableExprColOpTypeOrder
	tableExprColOpTypeOrderDesc

	tableExprColOpTypePointMask      = tableExprColOpTypeEqual | tableExprColOpTypeJoin
	tableExprColOpTypeScanMask       = tableExprColOpTypeEqual | tableExprColOpTypeJoin | tableExprColOpTypeRange
	tableExprColOpTypeOrderMask      = tableExprColOpTypeOrder | tableExprColOpTypeOrderDesc
	tableExprColOpTypeGroupOrderMask = tableExprColOpTypeGroup | tableExprColOpTypeOrder | tableExprColOpTypeOrderDesc
)

func (t tableExprColOpType) isScan() bool {
	return tableExprColOpTypeScanMask&t != 0
}

func (t tableExprColOpType) isPointScan() bool {
	return tableExprColOpTypePointMask&t != 0
}

func (t tableExprColOpType) isEQ() bool {
	return tableExprColOpTypeEqual&t != 0
}

func (t tableExprColOpType) isRange() bool {
	return tableExprColOpTypeRange&t != 0
}

func (t tableExprColOpType) isOrder() bool {
	return tableExprColOpTypeOrderMask&t != 0
}

func (t tableExprColOpType) isGroupOrder() bool {
	return tableExprColOpTypeGroupOrderMask&t != 0
}

func (t tableExprColOpType) isOrderDesc() bool {
	return tableExprColOpTypeOrderDesc&t != 0
}

func (t tableExprColOpType) isJoin() bool {
	return tableExprColOpTypeJoin&t != 0
}

type tableExprColExpr struct {
	Column  *ast.ColumnName
	Schema  string
	Table   string
	Col     string
	tp      tableExprColOpType
	mixedTp bool
	//stat          *columnInfoStats
	pushed        bool
	ignore        int
	scanRefCount  int
	isPrimaryKey0 bool
}

func (stc *tableExprColExpr) copy() *tableExprColExpr {
	return &tableExprColExpr{
		Column: stc.Column,
		Schema: stc.Schema,
		Table:  stc.Table,
		Col:    stc.Col,
		tp:     stc.tp,
		//stat:         stc.stat,
		pushed:       stc.pushed,
		ignore:       stc.ignore,
		scanRefCount: stc.scanRefCount,
	}
}

func (stc *tableExprColExpr) isIgnore() bool {
	return stc.ignore != 0
}

// func (stc *tableExprColExpr) getStat() *columnInfoStats {
// 	return stc.stat
// }

// func (stc *tableExprColExpr) setStat(stat *columnInfoStats) {
// 	stc.stat = stat
// }

func (stc *tableExprColExpr) add(...tableExpr) {
}

func (stc *tableExprColExpr) id() string {
	if stc.Table != "" {
		return stc.Table + "." + stc.Col
	}
	return stc.Col
}

func (stc *tableExprColExpr) empty() bool {
	return false
}

type tableExprColExprSet struct {
	cols *collections.SortedMap[string, *tableExprColExpr]
}

func (stcs *tableExprColExprSet) add(col *tableExprColExpr) {
	if stcs.cols == nil {
		stcs.cols = collections.NewSortedMap[string, *tableExprColExpr]()
	}
	if !stcs.cols.Exists(col.id()) {
		stcs.cols.Put(col.id(), col)
	}
}

func (stcs *tableExprColExprSet) empty() bool {
	return stcs == nil || stcs.cols == nil || stcs.cols.Len() == 0
}

type tableExprOr struct {
	expr []tableExpr
}

func (st *tableExprOr) add(expr ...tableExpr) {
	for _, e := range expr {
		if e == nil || e.empty() {
			continue
		}
		st.expr = append(st.expr, e)
	}
}

func (st *tableExprOr) empty() bool {
	return len(st.expr) == 0
}

type tableExprAnd struct {
	expr []tableExpr
}

func (st *tableExprAnd) add(expr ...tableExpr) {
	for _, e := range expr {
		if e == nil || e.empty() {
			continue
		}
		st.expr = append(st.expr, e)
	}
}

func (st *tableExprAnd) empty() bool {
	return len(st.expr) == 0
}

// @TODO 不应该局限于CNF，而是要处理很多情况，如NOT等非操作
type tableExprColExprCNF struct {
	exprs []*tableExprColExpr
}

func (s *tableExprColExprCNF) clone() *tableExprColExprCNF {
	clone := &tableExprColExprCNF{}
	for _, e := range s.exprs {
		clone.add(e.copy())
	}
	return clone
}

func (s *tableExprColExprCNF) append(cols ...*tableExprColExpr) {
	s.exprs = append(s.exprs, cols...)
}

// A ⋀ A = A
func (s *tableExprColExprCNF) add(c *tableExprColExpr) {
	for i, e := range s.exprs {
		if e.Schema == c.Schema && e.Table == c.Table && e.Col == c.Col {
			if e.tp > c.tp {
				// For pushed down expressions, if already exists and not Group Order, don't push down
				// Because it's uncertain whether pushdown will use index
				if c.pushed && !e.tp.isGroupOrder() {
					return
				}
				s.exprs[i] = c
			}
			return
		}
	}
	s.exprs = append(s.exprs, c)
}

// table col expr dnf
type tableExprColExprDNF struct {
	exprs []*tableExprColExprCNF
}

func (tdf *tableExprColExprDNF) getCol(i, j int) *tableExprColExpr {
	return tdf.exprs[i].exprs[j]
}

func (tdf *tableExprColExprDNF) delCol(i, j int) {
	tdf.exprs[i].exprs = append(tdf.exprs[i].exprs[:j], tdf.exprs[i].exprs[j+1:]...)
}

func (tdf *tableExprColExprDNF) addCol(col *tableExprColExpr) {
	if len(tdf.exprs) == 0 {
		cnf := &tableExprColExprCNF{}
		cnf.add(col)
		tdf.exprs = append(tdf.exprs, cnf)
	} else {
		for _, expr := range tdf.exprs {
			expr.add(col)
		}
	}
}

func (tdf *tableExprColExprDNF) add(expr *tableExprColExprCNF) {
	tdf.exprs = append(tdf.exprs, expr)
}

func tableExprColExprToDNF(expr tableExpr) tableExprColExprDNF {
	exprs := tableExprColExprToDNFSlice(expr)
	dnf := tableExprColExprDNF{}
	for _, cnf := range exprs {
		dnf.add(&tableExprColExprCNF{exprs: cnf})
	}
	return dnf
}

func tableExprColExprToDNFSlice(expr tableExpr) [][]*tableExprColExpr {
	if expr == nil {
		return nil
	}
	switch e := expr.(type) {
	case *tableExprColExpr: // leaf node
		return [][]*tableExprColExpr{{e}}
	case *tableExprOr:
		// or node : dnf recursively and combine results
		result := [][]*tableExprColExpr{}
		for _, child := range e.expr {
			childExprs := tableExprColExprToDNFSlice(child)
			if len(childExprs) > 0 {
				result = append(result, childExprs...)
			}
		}
		return result
	case *tableExprAnd:
		// and node : cartesian product of child results
		results := [][][]*tableExprColExpr{}
		for _, child := range e.expr {
			childExprs := tableExprColExprToDNFSlice(child)
			if len(childExprs) > 0 {
				results = append(results, childExprs)
			}
		}
		return tableExprCartesianProduct(results)
	default:
		slog.Error("unknown table expr type", "type", fmt.Sprintf("%T", expr))
	}
	return nil
}

func tableExprCartesianProduct(lists [][][]*tableExprColExpr) [][]*tableExprColExpr {

	if len(lists) == 0 {
		return [][]*tableExprColExpr{}
	}

	result := [][]*tableExprColExpr{{}}
	for _, lst := range lists {
		var newResult [][]*tableExprColExpr
		for _, x := range result {
			for _, y := range lst {
				// combine x and y
				newCombination := append([]*tableExprColExpr{}, x...)
				newCombination = append(newCombination, y...)
				newResult = append(newResult, newCombination)
			}
		}
		result = newResult
	}
	return result
}

type tableExprSelColExpr struct {
	Schema string
	Table  string
	Col    string
	asName string
}

func (t *tableExprSelColExpr) Clone() *tableExprSelColExpr {
	return &tableExprSelColExpr{
		Schema: t.Schema,
		Table:  t.Table,
		Col:    t.Col,
		asName: t.asName,
	}
}

type tableExprSelFieldColExprs struct {
	fields []*ast.SelectField
	cols   []*tableExprSelColExpr
}

func (t *tableExprSelFieldColExprs) getCol(schema, table, col string) *tableExprSelColExpr {
	for _, c := range t.cols {
		if schema != "" && c.Schema != schema {
			continue
		}
		if table != "" && c.Table != table {
			continue
		}
		if c.Col == col || col == c.asName {
			return c
		}
	}
	return nil
}

func (t *tableExprSelFieldColExprs) addCol(col *tableExprSelColExpr) {
	t.cols = append(t.cols, col)
}

func (tsf *tableExprSelFieldColExprs) addField(field *ast.SelectField) {
	tsf.fields = append(tsf.fields, field)
}
