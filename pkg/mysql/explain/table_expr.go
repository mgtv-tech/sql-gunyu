package explain

import (
	"fmt"
	"log/slog"
	"strings"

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

func (table *SQLAbstractTable) parseWhereExpr(whereExpr ast.Node) tableExpr {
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

func (table *SQLAbstractTable) pushdown() {
	/*
	   	             or
	   	            / \
	   	          and  c
	   	         / \
	   	        a   b

	   				 or
	   			    / \
	   			and    and
	   			/ \    / \
	   		   1   2  3   4


	   			       and
	   			      /   \
	   			     or    or
	   			    / \    / \
	   			  and  c  d   e
	   			 / \
	   			a   b


	   			       and
	   			      /   \
	   			     or    or
	   			    / \    / \
	   			  and  c  d   e
	   			 / \
	   			a   b

	   //
	*/

	// pushdown: Push WHERE expressions to inner layers. Not all cases can be pushed down, and even if pushed, the database may not use it.
	// This is not database pushdown, but for reference.
	// For databases, cases that cannot be pushed down include:
	// Non-deterministic Functions
	// Correlated Subqueries
	// Post-aggregation Filtering
	// UDFs
	// Cross-table Column Operations
	// UNION/INTERSECT/EXCEPT
	// CTE
	// Implicit Type Conversions
	// Window Functions
	// LIMIT/OFFSET

	if table.whereExprDNF.empty() && table.ordsCols.empty() &&
		table.joinOnCols.empty() && table.usingCols.empty() {
		for _, sub := range table.subTables {
			sub.pushdown()
		}
	}

	// fast path
	pushdownExpr := false
	for _, sub := range table.subTables {
		if sub.pushdownExpr {
			pushdownExpr = true
			break
		}
	}
	if !pushdownExpr {
		return
	}

	// update
	// select u.age as a from () whereExpr a > 10
	for _, andExpr := range table.whereExprDNF.exprs {
		for _, expr := range andExpr.exprs {
			if expr.Table == table.asName {
				expr.Table = ""
			}

			col := table.fieldCols.getCol(expr.Schema, expr.Table, expr.Col)
			if col != nil {
				// u.age as a ... a > 10;  `a > 10`` => `u.age > 10`
				if col.asName != "" { // a => age
					//expr.AsCol = expr.Col
					expr.Col = col.Col
				}
				// select u.id, u.age from (select * from users) u where u.age > 1;
				if col.Table != "" {
					if col.Table != table.asName {
						expr.Table = col.Table
					}
					expr.Schema = col.Schema
				}
			}
		}
	}

	// pushdown join conditions
	if table.astTableName == nil {
		// join on, using
		for _, on := range table.joinOnCols.cols.Values() {
			// logic or
			table.whereExprDNF.add(&tableExprColExprCNF{
				exprs: []*tableExprColExpr{on},
			})
		}
		for _, using := range table.usingCols.cols.Values() {
			table.whereExprDNF.add(&tableExprColExprCNF{
				exprs: []*tableExprColExpr{using},
			})
		}

		// orders
		for _, ord := range table.ordsCols.cols.Values() {
			table.whereExprDNF.addCol(ord)
		}
	}

	dnf := &table.whereExprDNF
	for _, sub := range table.subTables {
		if !sub.pushdownExpr {
			continue
		}
		toExprs1 := tableExprColExprDNF{}
		for i := range dnf.exprs {
			toExprs2 := tableExprColExprCNF{}
			for j := 0; j < len(dnf.exprs[i].exprs); {
				expr := dnf.getCol(i, j)
				// select u.age from (select * from users) u whereExpr u.age > 10
				// select u.age from (select u.id, u.age, o.id from users u join orders o ON u.id=o.user_id) u whereExpr u.age > 10
				if sub.isTable(expr.Schema, expr.Table, true) || expr.Table == "" {
					if sub.fieldCols.getCol("", "", expr.Col) != nil {
						if sub.astTableName == nil {
							expr.pushed = true
						}
						toExprs2.add(expr)
						expr.Table = sub.tableName()
						dnf.delCol(i, j)
						continue
					}
				}
				j++
			}
			if !toExprs2.empty() {
				toExprs1.add(&toExprs2)
			}
		}

		if !toExprs1.empty() {
			sub.whereExprDNF.cartesianProduct(&toExprs1)
		}
	}

	for _, sub := range table.subTables {
		sub.pushdown()
	}
}

func (table *SQLAbstractTable) projection() {
	// @TODO
	// Trim projection to facilitate subsequent covering index calculation
}

func (table *SQLAbstractTable) pullFields() {

	for _, sub := range table.subTables {
		sub.pullFields()
	}

	// select *, age as a
	// select u.*, e.*
	// select ... from (select u.id, u.age, o.id from users u join orders o on u.id=o.uid ) uo where age > 100
	// select ... from () u join () e on u.id = e.id
	// select ... from () u

	if table.astTableName != nil {
		schemaName := table.astTableName.Schema.O
		tableName := table.astTableName.Name.O
		if table.asName != "" {
			tableName = table.asName
		}
		fields := table.fieldCols.fields
		if len(fields) == 0 {
			fields = append(fields, &ast.SelectField{
				WildCard: &ast.WildCardField{},
			})
		}
		for _, sel := range fields {
			if sel.Expr != nil {
				// @TODO :
				// SELECT department_id, MAX(salary) AS max_salary FROM employees
				// 			GROUP BY department_id ORDER BY max_salary DESC;
				if col, ok := sel.Expr.(*ast.ColumnNameExpr); ok {
					table.fieldCols.addCol(&tableExprSelColExpr{
						Schema: schemaName,
						Table:  tableName,
						Col:    col.Name.Name.O,
						asName: sel.AsName.O,
					})
				}
			} else if sel.WildCard != nil && table.tableInfo != nil { // add all columns
				for _, col := range table.tableInfo.Columns {
					table.fieldCols.addCol(&tableExprSelColExpr{
						Schema: schemaName,
						Table:  tableName,
						Col:    col.Meta.Name,
					})
				}
			}
		}
	}
}

func (table *SQLAbstractTable) isTable(schema string, tableName string, exact bool) bool {
	if schema != "" && table.astTableName != nil && table.astTableName.Schema.O != schema {
		return false
	}

	if !exact {
		return (table.asName != "" && table.isSameTableName(table.asName, tableName)) ||
			(table.astTableName != nil && table.isSameTableName(table.astTableName.Name.O, tableName))
	}
	if table.asName != "" {
		return table.isSameTableName(table.asName, tableName)
	}
	if table.astTableName != nil {
		return table.isSameTableName(table.astTableName.Name.O, tableName)
	}
	return false
}

func (table *SQLAbstractTable) isSameTableName(a, b string) bool {
	if !table.lowerTableName {
		return a == b
	}
	return strings.EqualFold(a, b)
}

func (table *SQLAbstractTable) tableName() string {
	if table.asName != "" {
		return table.asName
	}
	if table.astTableName != nil {
		return table.astTableName.Name.O
	}
	return ""
}

func (tc *SQLAbstractTable) newTableExprCol(col *ast.ColumnName, tp tableExprColOpType) *tableExprColExpr {
	tn := col.Table.O
	if tc.lowerTableName {
		tn = strings.ToLower(tn)
	}
	return &tableExprColExpr{Column: col,
		Schema: col.Schema.O,
		Table:  tn,
		tp:     tp,
		Col:    col.Name.O}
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
func (t *tableExprColExprCNF) add(c *tableExprColExpr) {
	for i, e := range t.exprs {
		if e.Schema == c.Schema && e.Table == c.Table && e.Col == c.Col {
			if e.tp > c.tp {
				// For pushed down expressions, if already exists and not Group Order, don't push down
				// Because it's uncertain whether pushdown will use index
				if c.pushed && !e.tp.isGroupOrder() {
					return
				}
				t.exprs[i] = c
			}
			return
		}
	}
	t.exprs = append(t.exprs, c)
}

func (t *tableExprColExprCNF) empty() bool {
	return len(t.exprs) == 0
}

// table col expr dnf
type tableExprColExprDNF struct {
	exprs []*tableExprColExprCNF
}

func (tdf *tableExprColExprDNF) empty() bool {
	return len(tdf.exprs) == 0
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

// DNF ⋀ DNF = (A ⋁ B ) ⋀ (C ⋁ D)
// 1. distributive law :  => (A ⋀ (C ⋁ D)) ⋁ (B ⋀ (C ⋁ D))
// 2. distributive law :  => ((A ⋀ C) ⋁ (A ⋀ D)) ⋁ ((B ⋀ C) ⋁ (B ⋀ D))
// 3. associative law  :  => (A ⋀ C) ⋁ (A ⋀ D) ⋁ (B ⋀ C) ⋁ (B ⋀ D)
func (tdf *tableExprColExprDNF) cartesianProduct(b *tableExprColExprDNF) {
	if b.empty() {
		return
	}
	if tdf.empty() {
		tdf.exprs = b.exprs
		return
	}

	res := []*tableExprColExprCNF{}
	for _, x := range tdf.exprs {
		for _, y := range b.exprs {
			cnf := &tableExprColExprCNF{}
			cnf.exprs = append(cnf.exprs, x.exprs...)
			for _, expr := range y.exprs {
				cnf.add(expr)
			}
			res = append(res, cnf)
		}
	}

	tdf.exprs = res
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
