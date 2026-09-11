package parser

import pgquery "github.com/pganalyze/pg_query_go/v6"

// Do not use the generic expression walker: comparisons inside function
// arguments, CASE, subqueries or arithmetic do not prove a search predicate.
func collectIndexPredicates(sql string, node *pgquery.Node, clause string, block int) []Condition {
	if node == nil {
		return nil
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if boolean.GetBoolop() != pgquery.BoolExprType_AND_EXPR && boolean.GetBoolop() != pgquery.BoolExprType_OR_EXPR {
			return nil
		}
		var result []Condition
		for _, arg := range boolean.GetArgs() {
			result = append(result, collectIndexPredicates(sql, arg, clause, block)...)
		}
		return result
	}
	var operands []*pgquery.Node
	operator := ""
	if null := node.GetNullTest(); null != nil && null.GetNulltesttype() == pgquery.NullTestType_IS_NULL && !null.GetArgisrow() {
		operands = []*pgquery.Node{null.GetArg()}
		operator = "IS NULL"
	} else if expr := node.GetAExpr(); expr != nil {
		// Schema-qualified operators may have unrelated semantics.
		if len(expr.GetName()) != 1 {
			return nil
		}
		operator = expressionOperator(expr)
		switch expr.GetKind() {
		case pgquery.A_Expr_Kind_AEXPR_OP:
			if operator != "=" && operator != "<" && operator != "<=" && operator != ">" && operator != ">=" {
				return nil
			}
			if !indexPredicateOperand(expr.GetLexpr()) || !indexPredicateOperand(expr.GetRexpr()) {
				return nil
			}
			operands = []*pgquery.Node{expr.GetLexpr(), expr.GetRexpr()}
		case pgquery.A_Expr_Kind_AEXPR_IN, pgquery.A_Expr_Kind_AEXPR_BETWEEN:
			if expr.GetKind() == pgquery.A_Expr_Kind_AEXPR_IN && operator != "=" {
				return nil
			}
			list := expr.GetRexpr().GetList()
			if list == nil || len(list.GetItems()) == 0 {
				return nil
			}
			for _, item := range list.GetItems() {
				if !indexPredicateOperand(item) || item.GetColumnRef() != nil {
					return nil
				}
			}
			operands = []*pgquery.Node{expr.GetLexpr()}
		default:
			return nil
		}
	}
	var result []Condition
	for _, operand := range operands {
		column, ok := convertColumnReference(sql, operand.GetColumnRef())
		if !ok {
			continue
		}
		column.QueryBlockID = block
		result = append(result, Condition{Kind: ConditionIndexPredicate, QueryBlockID: block, Clause: clause, Column: column, Operator: operator, Location: column.Location})
	}
	return result
}

func indexPredicateOperand(node *pgquery.Node) bool {
	if node == nil {
		return false
	}
	if node.GetColumnRef() != nil || node.GetParamRef() != nil {
		return true
	}
	if value := node.GetAConst(); value != nil {
		return !value.GetIsnull()
	}
	if cast := node.GetTypeCast(); cast != nil {
		return cast.GetArg().GetColumnRef() == nil && indexPredicateOperand(cast.GetArg())
	}
	return false
}
