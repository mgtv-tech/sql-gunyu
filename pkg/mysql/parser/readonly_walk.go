package parser

// WalkExprColumnsReadOnly traverses an AST expression tree in deterministic
// source order and invokes fn for every non-nil ColumnName encountered.
// Unlike Node.Accept, it never mutates child pointers on shared AST nodes.
func WalkExprColumnsReadOnly(expr ExprNode, fn func(*ColumnName)) {
	if fn == nil {
		return
	}
	walkExprColumnsReadOnly(expr, false, func(col *ColumnName, _ bool) { fn(col) })
}

// WalkExprColumnsScopedReadOnly traverses an AST expression tree without
// mutating AST pointers and invokes fn for every non-nil ColumnName, passing
// inNestedQuery=true once traversal enters a subquery, derived query, or CTE.
func WalkExprColumnsScopedReadOnly(expr ExprNode, fn func(col *ColumnName, inNestedQuery bool)) {
	if fn == nil {
		return
	}
	walkExprColumnsReadOnly(expr, false, fn)
}

// WalkJoinColumnsReadOnly traverses a FROM/JOIN result-set tree without
// mutating AST pointers and invokes fn for every ColumnName encountered in
// JOIN ON/USING clauses and nested derived queries.
func WalkJoinColumnsReadOnly(node ResultSetNode, fn func(*ColumnName)) {
	if fn == nil {
		return
	}
	walkJoinColumnsReadOnly(node, false, func(col *ColumnName, _ bool) { fn(col) })
}

// WalkJoinColumnsScopedReadOnly traverses a FROM/JOIN result-set tree without
// mutating AST pointers, reporting inNestedQuery=false for the current block's
// JOIN ON/USING clauses and inNestedQuery=true for nested derived queries.
func WalkJoinColumnsScopedReadOnly(node ResultSetNode, fn func(col *ColumnName, inNestedQuery bool)) {
	if fn == nil {
		return
	}
	walkJoinColumnsReadOnly(node, false, fn)
}

// WalkResultSetColumnsReadOnly traverses a SELECT or set-operation AST without
// mutating AST pointers and invokes fn for every ColumnName encountered.
func WalkResultSetColumnsReadOnly(node ResultSetNode, fn func(*ColumnName)) {
	if fn == nil {
		return
	}
	walkResultSetColumnsReadOnly(node, false, func(col *ColumnName, _ bool) { fn(col) })
}

func walkExprColumnsReadOnly(expr ExprNode, nested bool, fn func(*ColumnName, bool)) {
	switch node := expr.(type) {
	case nil:
		return
	case *ColumnNameExpr:
		if node != nil && node.Name != nil {
			fn(node.Name, nested)
		}
	case *BinaryOperationExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.L, nested, fn)
		walkExprColumnsReadOnly(node.R, nested, fn)
	case *UnaryOperationExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.V, nested, fn)
	case *ParenthesesExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
	case *FuncCallExpr:
		if node == nil {
			return
		}
		for _, arg := range node.Args {
			walkExprColumnsReadOnly(arg, nested, fn)
		}
	case *AggregateFuncExpr:
		if node == nil {
			return
		}
		for _, arg := range node.Args {
			walkExprColumnsReadOnly(arg, nested, fn)
		}
	case *WindowFuncExpr:
		if node == nil {
			return
		}
		for _, arg := range node.Args {
			walkExprColumnsReadOnly(arg, nested, fn)
		}
		walkWindowSpecColumnsReadOnly(&node.Spec, nested, fn)
	case *FuncCastExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
	case *SetCollationExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
	case *MatchAgainst:
		if node == nil {
			return
		}
		for _, col := range node.ColumnNames {
			if col != nil {
				fn(col, nested)
			}
		}
		walkExprColumnsReadOnly(node.Against, nested, fn)
	case *PatternInExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
		if node.Sel != nil {
			walkExprColumnsReadOnly(node.Sel, true, fn)
		}
		for _, item := range node.List {
			walkExprColumnsReadOnly(item, nested, fn)
		}
	case *PatternLikeOrIlikeExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
		walkExprColumnsReadOnly(node.Pattern, nested, fn)
	case *PatternRegexpExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
		walkExprColumnsReadOnly(node.Pattern, nested, fn)
	case *BetweenExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
		walkExprColumnsReadOnly(node.Left, nested, fn)
		walkExprColumnsReadOnly(node.Right, nested, fn)
	case *CaseExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Value, nested, fn)
		for _, wc := range node.WhenClauses {
			if wc != nil {
				walkExprColumnsReadOnly(wc.Expr, nested, fn)
				walkExprColumnsReadOnly(wc.Result, nested, fn)
			}
		}
		walkExprColumnsReadOnly(node.ElseClause, nested, fn)
	case *WhenClause:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
		walkExprColumnsReadOnly(node.Result, nested, fn)
	case *RowExpr:
		if node == nil {
			return
		}
		for _, val := range node.Values {
			walkExprColumnsReadOnly(val, nested, fn)
		}
	case *IsNullExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
	case *IsTruthExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Expr, nested, fn)
	case *VariableExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Value, nested, fn)
	case *ValuesExpr:
		if node != nil && node.Column != nil {
			walkExprColumnsReadOnly(node.Column, nested, fn)
		}
	case *DefaultExpr:
		if node != nil && node.Name != nil {
			fn(node.Name, nested)
		}
	case *ExistsSubqueryExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.Sel, true, fn)
	case *CompareSubqueryExpr:
		if node == nil {
			return
		}
		walkExprColumnsReadOnly(node.L, nested, fn)
		walkExprColumnsReadOnly(node.R, true, fn)
	case *SubqueryExpr:
		if node == nil {
			return
		}
		walkResultSetColumnsReadOnly(node.Query, true, fn)
	}
}

func walkWindowSpecColumnsReadOnly(spec *WindowSpec, nested bool, fn func(*ColumnName, bool)) {
	if spec == nil {
		return
	}
	if spec.PartitionBy != nil {
		for _, item := range spec.PartitionBy.Items {
			if item != nil {
				walkExprColumnsReadOnly(item.Expr, nested, fn)
			}
		}
	}
	if spec.OrderBy != nil {
		for _, item := range spec.OrderBy.Items {
			if item != nil {
				walkExprColumnsReadOnly(item.Expr, nested, fn)
			}
		}
	}
	if spec.Frame != nil {
		walkExprColumnsReadOnly(spec.Frame.Extent.Start.Expr, nested, fn)
		walkExprColumnsReadOnly(spec.Frame.Extent.End.Expr, nested, fn)
	}
}

func walkWithClauseColumnsReadOnly(with *WithClause, fn func(*ColumnName, bool)) {
	if with == nil {
		return
	}
	for _, cte := range with.CTEs {
		if cte != nil && cte.Query != nil {
			walkResultSetColumnsReadOnly(cte.Query.Query, true, fn)
		}
	}
}

func walkJoinColumnsReadOnly(node ResultSetNode, nested bool, fn func(*ColumnName, bool)) {
	switch n := node.(type) {
	case nil:
		return
	case *TableSource:
		if n == nil {
			return
		}
		switch src := n.Source.(type) {
		case *Join, *TableSource:
			walkJoinColumnsReadOnly(src, nested, fn)
		case *SubqueryExpr:
			if src != nil {
				walkResultSetColumnsReadOnly(src.Query, true, fn)
			}
		case *SelectStmt, *SetOprStmt, *SetOprSelectList:
			walkResultSetColumnsReadOnly(src, true, fn)
		}
	case *Join:
		if n == nil {
			return
		}
		walkJoinColumnsReadOnly(n.Left, nested, fn)
		walkJoinColumnsReadOnly(n.Right, nested, fn)
		if n.On != nil && n.On.Expr != nil {
			walkExprColumnsReadOnly(n.On.Expr, nested, fn)
		}
		for _, col := range n.Using {
			if col != nil {
				fn(col, nested)
			}
		}
	}
}

func walkLimitColumnsReadOnly(limit *Limit, nested bool, fn func(*ColumnName, bool)) {
	if limit == nil {
		return
	}
	walkExprColumnsReadOnly(limit.Count, nested, fn)
	walkExprColumnsReadOnly(limit.Offset, nested, fn)
}

func walkResultSetColumnsReadOnly(node ResultSetNode, nested bool, fn func(*ColumnName, bool)) {
	switch q := node.(type) {
	case nil:
		return
	case *Join, *TableSource:
		walkJoinColumnsReadOnly(q, nested, fn)
	case *SubqueryExpr:
		if q != nil {
			walkResultSetColumnsReadOnly(q.Query, true, fn)
		}
	case *SelectStmt:
		if q == nil {
			return
		}
		walkWithClauseColumnsReadOnly(q.With, fn)
		if q.Fields != nil {
			for _, f := range q.Fields.Fields {
				if f != nil {
					walkExprColumnsReadOnly(f.Expr, nested, fn)
				}
			}
		}
		if q.From != nil {
			walkJoinColumnsReadOnly(q.From.TableRefs, nested, fn)
		}
		walkExprColumnsReadOnly(q.Where, nested, fn)
		if q.GroupBy != nil {
			for _, item := range q.GroupBy.Items {
				if item != nil {
					walkExprColumnsReadOnly(item.Expr, nested, fn)
				}
			}
		}
		if q.Having != nil {
			walkExprColumnsReadOnly(q.Having.Expr, nested, fn)
		}
		if q.OrderBy != nil {
			for _, item := range q.OrderBy.Items {
				if item != nil {
					walkExprColumnsReadOnly(item.Expr, nested, fn)
				}
			}
		}
		walkLimitColumnsReadOnly(q.Limit, nested, fn)
		for _, row := range q.Lists {
			if row != nil {
				walkExprColumnsReadOnly(row, nested, fn)
			}
		}
	case *SetOprStmt:
		if q == nil {
			return
		}
		walkWithClauseColumnsReadOnly(q.With, fn)
		if q.SelectList != nil {
			walkResultSetColumnsReadOnly(q.SelectList, nested, fn)
		}
		if q.OrderBy != nil {
			for _, item := range q.OrderBy.Items {
				if item != nil {
					walkExprColumnsReadOnly(item.Expr, nested, fn)
				}
			}
		}
		walkLimitColumnsReadOnly(q.Limit, nested, fn)
	case *SetOprSelectList:
		if q == nil {
			return
		}
		walkWithClauseColumnsReadOnly(q.With, fn)
		for _, s := range q.Selects {
			if rs, ok := s.(ResultSetNode); ok {
				walkResultSetColumnsReadOnly(rs, nested, fn)
			}
		}
	}
}
