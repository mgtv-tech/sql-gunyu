package helper

import (
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/opcode"
	"github.com/pingcap/tidb/pkg/parser/test_driver"
)

type TableNameVisitor struct {
	TableName []*ast.TableName
	AsName    []string
}

func (s *TableNameVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.TableSource:
		tbn, ok := stmt.Source.(*ast.TableName)
		if ok {
			s.TableName = append(s.TableName, tbn)
			s.AsName = append(s.AsName, stmt.AsName.O)
		}
	}
	return node, false
}

func (s *TableNameVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type SelectStmtVisitor struct {
	SelectStmt []*ast.SelectStmt
}

func (s *SelectStmtVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.SelectStmt:
		s.SelectStmt = append(s.SelectStmt, stmt)
	}
	return node, false
}

func (s *SelectStmtVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type WhereVisitor struct {
	Wheres []ast.ExprNode
	Filter func(node ast.Node) bool
}

func (w *WhereVisitor) append(whereNode ast.ExprNode) {
	if whereNode != nil {
		w.Wheres = append(w.Wheres, whereNode)
	}
}

func (w *WhereVisitor) Enter(node ast.Node) (ast.Node, bool) {
	if w.Filter != nil && !w.Filter(node) {
		return node, false
	}
	switch stmt := node.(type) {
	case *ast.SelectStmt:
		if stmt.From == nil {
			return node, false
		}
		w.append(stmt.Where)
	case *ast.UpdateStmt:
		w.append(stmt.Where)
	case *ast.DeleteStmt:
		w.append(stmt.Where)
	case *ast.SetOprStmt:
	}
	return node, false
}

func (w *WhereVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type WhereInVisitor struct {
	PatternIn []*ast.PatternInExpr
}

func (w *WhereInVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.PatternInExpr:
		w.PatternIn = append(w.PatternIn, stmt)
	}
	return node, false
}

func (w *WhereInVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type LimitVisitor struct {
	Limit []*ast.Limit
}

func (w *LimitVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.Limit:
		w.Limit = append(w.Limit, stmt)
	}
	return node, false
}

func (w *LimitVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type SubqueryVisitor struct {
	Subqueries []*ast.SubqueryExpr
}

func (w *SubqueryVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.SubqueryExpr:
		w.Subqueries = append(w.Subqueries, stmt)
	}
	return node, false
}

func (w *SubqueryVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type TableNameWhereVisitor struct {
	Tables           []TableWhereInfo
	ContainsSubquery bool
}

type TableWhereInfo struct {
	Tables    []*ast.TableSource
	WhereExpr ast.ExprNode
}

func (t *TableNameWhereVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.SelectStmt:
		if stmt.From == nil || stmt.From.TableRefs == nil || stmt.Where == nil {
			return node, false
		}

		ts := ExtractTableNodeFromJoin(stmt.From.TableRefs)
		if len(ts) > 0 {
			t.Tables = append(t.Tables, TableWhereInfo{
				Tables:    ts,
				WhereExpr: stmt.Where,
			})
		}
	case *ast.UpdateStmt:
		if stmt.TableRefs == nil || stmt.TableRefs.TableRefs == nil || stmt.Where == nil {
			return node, false
		}
		ts := ExtractTableNodeFromJoin(stmt.TableRefs.TableRefs)
		if len(ts) > 0 {
			t.Tables = append(t.Tables, TableWhereInfo{
				Tables:    ts,
				WhereExpr: stmt.Where,
			})
		}
	case *ast.DeleteStmt:
		if stmt.TableRefs == nil || stmt.TableRefs.TableRefs == nil || stmt.Where == nil {
			return node, false
		}
		ts := ExtractTableNodeFromJoin(stmt.TableRefs.TableRefs)
		if len(ts) > 0 {
			t.Tables = append(t.Tables, TableWhereInfo{
				Tables:    ts,
				WhereExpr: stmt.Where,
			})
		}

	case *ast.SetOprStmt:
		if stmt.SelectList == nil || len(stmt.SelectList.Selects) == 0 {
			return node, true
		}
		if !t.ContainsSubquery {
			for _, selectStmt := range stmt.SelectList.Selects {
				selectStmt.Accept(t)
			}
		}
	default:
		return node, false
	}
	return node, !t.ContainsSubquery
}

func (t *TableNameWhereVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

func ExtractTableNodeFromJoin(node *ast.Join) []*ast.TableSource {
	tableNames := []*ast.TableSource{}

	if node.Left != nil {
		switch tt := node.Left.(type) {
		case *ast.TableSource:
			ts, ok := node.Left.(*ast.TableSource)
			if ok {
				_, ok2 := ts.Source.(*ast.TableName)
				if ok2 {
					tableNames = append(tableNames, ts)
				}
			}
		case *ast.Join:
			tableNames = append(tableNames, ExtractTableNodeFromJoin(tt)...)
		}
	}

	if node.Right != nil {
		switch tt := node.Right.(type) {
		case *ast.TableSource:
			ts, ok := node.Right.(*ast.TableSource)
			if ok {
				_, ok2 := ts.Source.(*ast.TableName)
				if ok2 {
					tableNames = append(tableNames, ts)
				}
			}
		case *ast.Join:
			tableNames = append(tableNames, ExtractTableNodeFromJoin(tt)...)
		}
	}

	return tableNames
}

func ExtractTableNameNode2(node ast.ResultSetNode) *ast.TableName {
	if node != nil {
		ts, ok := node.(*ast.TableSource)
		if ok {
			tn, ok2 := ts.Source.(*ast.TableName)
			if ok2 {
				return tn
			}
		}
	}
	return nil
}

type ExprNodeVisitor struct {
	ExprNode  []ast.ExprNode
	CheckFunc func(node ast.ExprNode) bool
}

func (w *ExprNodeVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case ast.ExprNode:
		if w.CheckFunc != nil {
			return node, w.CheckFunc(stmt)
		}
		w.ExprNode = append(w.ExprNode, stmt)
	}
	return node, false
}

func (w *ExprNodeVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type ColumnVisitor struct {
	Columns   []*ast.ColumnName
	CheckFunc func(node *ast.ColumnName) bool
}

func (w *ColumnVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.ColumnNameExpr:
		if w.CheckFunc != nil {
			return node, w.CheckFunc(stmt.Name)
		}
		w.Columns = append(w.Columns, stmt.Name)
	}
	return node, false
}

func (w *ColumnVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type ColumnOpVisitor struct {
	ParentExpr []ast.ExprNode
	Cols       []*ast.ColumnNameExpr
}

func (w *ColumnOpVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.FuncCallExpr:
		for _, columnNameExpr := range stmt.Args {
			col, ok := columnNameExpr.(*ast.ColumnNameExpr)
			if !ok {
				continue
			}
			w.Cols = append(w.Cols, col)
			w.ParentExpr = append(w.ParentExpr, stmt)
		}
	case *ast.BinaryOperationExpr:
		if !NoUseIndexBinaryOperator(stmt.Op) {
			return stmt, false
		}
		if col, ok := stmt.L.(*ast.ColumnNameExpr); ok {
			w.Cols = append(w.Cols, col)
			w.ParentExpr = append(w.ParentExpr, stmt)
		}
		if col, ok := stmt.R.(*ast.ColumnNameExpr); ok {
			w.Cols = append(w.Cols, col)
			w.ParentExpr = append(w.ParentExpr, stmt)
		}
	case *ast.UnaryOperationExpr:
		if NoUseIndexUnaryOperator(stmt.Op) {
			col, ok := stmt.V.(*ast.ColumnNameExpr)
			if !ok {
				return stmt, false
			}
			w.Cols = append(w.Cols, col)
			w.ParentExpr = append(w.ParentExpr, stmt)
		}
	case *ast.PatternInExpr:
		// @TODO all other expr nodes

	}
	return node, false
}

func (w *ColumnOpVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type SubQueryNestedNumberVisitor struct {
	NestedNumber int
	nestedNumber *int
	CurrentLayer int
}

func (se *SubQueryNestedNumberVisitor) Enter(in ast.Node) (ast.Node, bool) {
	stmt, ok := in.(*ast.SubqueryExpr)
	if !ok {
		return in, false
	}

	if se.nestedNumber == nil {
		se.nestedNumber = &se.NestedNumber
		se.CurrentLayer = 1
	}

	if *se.nestedNumber < se.CurrentLayer {
		*se.nestedNumber = se.CurrentLayer
	}

	numExtractor := SubQueryNestedNumberVisitor{nestedNumber: se.nestedNumber, CurrentLayer: se.CurrentLayer + 1}
	stmt.Query.Accept(&numExtractor)

	return in, true
}

func (se *SubQueryNestedNumberVisitor) Leave(in ast.Node) (node ast.Node, ok bool) {
	return in, true
}

type LogicOrVisitor struct {
	LogicOrs []*ast.BinaryOperationExpr
}

func (w *LogicOrVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.BinaryOperationExpr:
		if stmt.Op == opcode.LogicOr {
			w.LogicOrs = append(w.LogicOrs, stmt)
		}
		return node, true
	}
	return node, false
}

func (w *LogicOrVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type JoinWhereTopLogicOrVisitor struct {
	From         *ast.TableRefsClause
	TopicLogicOr *ast.BinaryOperationExpr
}

func (w *JoinWhereTopLogicOrVisitor) Enter(node ast.Node) (ast.Node, bool) {

	switch stmt := node.(type) {
	case *ast.SelectStmt:
		if stmt.From == nil {
			return node, false
		}

		if stmt.From.TableRefs.Left == nil || stmt.From.TableRefs.Right == nil ||
			stmt.Where == nil {
			return node, false
		}

		logicOrVisitor := &LogicOrVisitor{}
		stmt.Where.Accept(logicOrVisitor)

		if len(logicOrVisitor.LogicOrs) > 0 {
			w.TopicLogicOr = logicOrVisitor.LogicOrs[0]
			w.From = stmt.From
			return node, true
		}
	}
	return node, false
}

func (w *JoinWhereTopLogicOrVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type JoinVisitor struct {
	From        []*ast.TableRefsClause
	Where       []ast.ExprNode
	CheckFunc   func(node *ast.SelectStmt) bool
	WhereNonNil bool
}

func (w *JoinVisitor) Enter(node ast.Node) (ast.Node, bool) {

	switch stmt := node.(type) {
	case *ast.SelectStmt:
		if stmt.From == nil {
			return node, false
		}

		if stmt.From.TableRefs.Left == nil || stmt.From.TableRefs.Right == nil ||
			(w.WhereNonNil && stmt.Where == nil) {
			return node, false
		}

		if w.CheckFunc != nil {
			return node, w.CheckFunc(stmt)
		}

		w.From = append(w.From, stmt.From)
		w.Where = append(w.Where, stmt.Where)
	}
	return node, false
}

func (w *JoinVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type BinaryOperationVisitor struct {
	BinaryOperation []*ast.BinaryOperationExpr
}

func (w *BinaryOperationVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.BinaryOperationExpr:
		w.BinaryOperation = append(w.BinaryOperation, stmt)
	}
	return node, false
}

func (w *BinaryOperationVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type FunctionVisitor struct {
	CheckFunction func(node *ast.FuncCallExpr) (stop bool)
	Function      []*ast.FuncCallExpr
}

func (w *FunctionVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.FuncCallExpr:
		if w.CheckFunction != nil {
			return node, w.CheckFunction(stmt)
		} else {
			w.Function = append(w.Function, stmt)
		}
	}
	return node, false
}

func (w *FunctionVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type ValueExprVisitor struct {
	ValueExpr []*test_driver.ValueExpr
	CheckFunc func(node *test_driver.ValueExpr) (stop bool)
}

func (w *ValueExprVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *test_driver.ValueExpr:
		if w.CheckFunc != nil {
			return node, w.CheckFunc(stmt)
		}
		w.ValueExpr = append(w.ValueExpr, stmt)
	}
	return node, false
}

func (w *ValueExprVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}

type WindowFuncVisitor struct {
	Funcs  []ast.ExprNode
	Handle func(node *ast.WindowFuncExpr) bool
}

func (w *WindowFuncVisitor) append(winFunc *ast.WindowFuncExpr) {
	w.Funcs = append(w.Funcs, winFunc)
}

func (w *WindowFuncVisitor) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.WindowFuncExpr:
		if w.Handle != nil {
			return node, w.Handle(stmt)
		}
		w.append(stmt)
	}
	return node, false
}
func (w *WindowFuncVisitor) Leave(in ast.Node) (out ast.Node, ok bool) {
	return in, true
}
