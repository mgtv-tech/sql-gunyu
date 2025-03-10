package helper

import (
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func ToColumnName(node ast.ExprNode) *ast.ColumnName {
	expr, ok := node.(*ast.ColumnNameExpr)
	if !ok {
		return nil
	}
	return expr.Name
}

func ColsContainOption(cols []*ast.ColumnOption, options ...ast.ColumnOptionType) bool {
	for _, tp := range options {
		for _, op := range cols {
			if tp == op.Tp {
				return true
			}
		}
	}
	return false
}

func VisitWhereExpr(visitor func(ast.ExprNode) bool, nodes ...ast.ExprNode) {
	for _, node := range nodes {
		if node == nil {
			continue
		}

		if visitor(node) {
			continue
		}

		switch x := node.(type) {
		case *ast.PatternLikeOrIlikeExpr: // WHERE status LIKE 'abc'
			VisitWhereExpr(visitor, x.Pattern)
		case *ast.BinaryOperationExpr: // WHERE status = 1
			VisitWhereExpr(visitor, x.L, x.R)
		case *ast.UnaryOperationExpr: // WHERE NOT(status)
			VisitWhereExpr(visitor, x.V)
		case *ast.BetweenExpr: // WHERE status BETWEEN 1 AND 10
			VisitWhereExpr(visitor, x.Expr, x.Left, x.Right)
		case *ast.PatternInExpr: // WHERE status IN (1, 2, 3)
			VisitWhereExpr(visitor, x.Expr)
			VisitWhereExpr(visitor, x.Sel)
			VisitWhereExpr(visitor, x.List...)
		case *ast.ParenthesesExpr: // WHERE (status = 1)
			VisitWhereExpr(visitor, x.Expr)
		case *ast.PatternRegexpExpr: // WHERE status REGEXP 'abc'
			VisitWhereExpr(visitor, x.Expr, x.Pattern)
		case *ast.CompareSubqueryExpr: // WHERE status = (SELECT id FROM users)
			VisitWhereExpr(visitor, x.L, x.R)
		case *ast.IsTruthExpr: // WHERE status IS TRUE
			VisitWhereExpr(visitor, x.Expr)
		case *ast.IsNullExpr: // WHERE status IS NULL
			VisitWhereExpr(visitor, x.Expr)
		case *ast.ExistsSubqueryExpr: // WHERE EXISTS (SELECT id FROM users)
			VisitWhereExpr(visitor, x.Sel)
		case *ast.RowExpr: // WHERE (col1,col2) = (SELECT col3, col4 FROM t2 WHERE id = 10); ref : https://dev.mysql.com/doc/refman/9.0/en/row-subqueries.html
			VisitWhereExpr(visitor, x.Values...)
		}
	}
}

func ResultSetNodeToTableName(node ast.ResultSetNode) (*ast.TableSource, *ast.TableName) {
	if node == nil {
		return nil, nil
	}

	source, ok := node.(*ast.TableSource)
	if !ok {
		return nil, nil
	}

	table, ok := source.Source.(*ast.TableName)
	if !ok {
		return nil, nil
	}
	return source, table
}

func ToSelectSubquery(node ast.ExprNode) *ast.SelectStmt {
	subquery, ok := node.(*ast.SubqueryExpr)
	if !ok {
		return nil
	}
	selectStmt, ok := subquery.Query.(*ast.SelectStmt)
	if !ok {
		return nil
	}
	return selectStmt
}

func GetJoinTableCount(node ast.Node) int {
	c := getJoinTableCount(node)
	if c > 1 {
		return c
	}
	return 0
}

func getJoinTableCount(node ast.Node) int {
	if node == nil {
		return 0
	}

	switch x := node.(type) {
	case *ast.Join:
		return getJoinTableCount(x.Left) + getJoinTableCount(x.Right)
	case *ast.SelectStmt:
		if x.From == nil {
			return 0
		}
		return getJoinTableCount(x.From.TableRefs)
	case *ast.TableSource:
		if x.Source == nil {
			return 0
		}
		// SelectStmt, SubqueryExpr, TableSource, TableName, Join and SetOprStmt.
		switch y := x.Source.(type) {
		case *ast.SelectStmt:
			return getJoinTableCount(y)
		case *ast.SubqueryExpr:
			return getJoinTableCount(y.Query)
		case *ast.TableName:
			return 1
		case *ast.Join:
			return getJoinTableCount(y)
		case *ast.SetOprStmt:
			count := 0
			for _, sel := range y.SelectList.Selects {
				c := getJoinTableCount(sel)
				if c > 1 {
					count += c
				}
			}
			return count
		}
	}
	return 0
}

// func GetWhereFuzzyMatch(ctx *common.CommonContext, nodes ...ast.ExprNode) []string {
// 	var matched []string

// 	// @TODO 验证From是表且列是索引，同时考虑CNF和DNF情况
// 	VisitWhereExpr(ctx, func(node ast.ExprNode) bool {
// 		switch x := node.(type) {
// 		case *ast.PatternLikeOrIlikeExpr:
// 			if x.Pattern != nil {
// 				datum := evalStringExprNode(ctx, x.Pattern)
// 				if datum == "" {
// 					return false
// 				}

// 				if datum[0] == '%' || datum[0] == '_' {
// 					colName := x.
// 					matched = append(matched, x)
// 				}
// 			}
// 		}
// 		return false
// 	}, nodes...)

// 	return matched
// }

func ValueExprToUint64(node ast.ValueExpr) (uint64, bool) {
	val := node.GetValue()
	if val == nil {
		return 0, false
	}
	switch v := val.(type) {
	case int64:
		return uint64(v), true
	case uint64:
		return v, true
	case int32:
		return uint64(v), true
	case uint32:
		return uint64(v), true
	case int16:
		return uint64(v), true
	case uint16:
		return uint64(v), true
	case int8:
		return uint64(v), true
	case uint8:
		return uint64(v), true
	}
	return 0, false
}

func ExprIsColumnOperator(node ast.ExprNode) bool {
	switch node.(type) {
	case *ast.ColumnNameExpr:
		return true
	}
	return false
}
