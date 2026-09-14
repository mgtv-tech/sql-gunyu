package parser

import (
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// PlanFilterTerm is one direct column predicate from a native Filter. The
// parser accepts only constant peers and retains qualifiers for bound matching.
type PlanFilterTerm struct {
	Column   ColumnReference
	Operator string
}

// ParsePlanFilterTerms parses a native Filter as a boolean tree of direct
// column predicates. Functions, column peers, parameters, NOT, malformed
// expressions, and appended statements are rejected as a whole.
func ParsePlanFilterTerms(expression string) ([]PlanFilterTerm, bool) {
	if strings.TrimSpace(expression) == "" {
		return nil, false
	}
	const prefix = "SELECT 1 WHERE "
	tree, err := pgquery.Parse(prefix + expression)
	if err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt() == nil {
		return nil, false
	}
	selectStatement := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	if selectStatement == nil || selectStatement.GetWhereClause() == nil {
		return nil, false
	}
	terms, ok := collectPlanFilterTerms(prefix+expression, selectStatement.GetWhereClause())
	return terms, ok && len(terms) > 0
}

func collectPlanFilterTerms(sql string, node *pgquery.Node) ([]PlanFilterTerm, bool) {
	if node == nil {
		return nil, false
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if boolean.GetBoolop() != pgquery.BoolExprType_AND_EXPR && boolean.GetBoolop() != pgquery.BoolExprType_OR_EXPR {
			return nil, false
		}
		var result []PlanFilterTerm
		for _, argument := range boolean.GetArgs() {
			terms, ok := collectPlanFilterTerms(sql, argument)
			if !ok {
				return nil, false
			}
			result = append(result, terms...)
		}
		return result, len(result) > 0
	}
	if null := node.GetNullTest(); null != nil {
		if null.GetArgisrow() || null.GetNulltesttype() != pgquery.NullTestType_IS_NULL {
			return nil, false
		}
		column, ok := convertColumnReference(sql, null.GetArg().GetColumnRef())
		if !ok {
			return nil, false
		}
		return []PlanFilterTerm{{Column: column, Operator: "IS NULL"}}, true
	}
	expression := node.GetAExpr()
	if expression == nil || len(expression.GetName()) != 1 {
		return nil, false
	}
	operator := expressionOperator(expression)
	switch expression.GetKind() {
	case pgquery.A_Expr_Kind_AEXPR_OP:
		if !directPlanFilterOperator(operator) {
			return nil, false
		}
		left, leftOK := convertColumnReference(sql, expression.GetLexpr().GetColumnRef())
		right, rightOK := convertColumnReference(sql, expression.GetRexpr().GetColumnRef())
		if leftOK == rightOK {
			return nil, false
		}
		peer := expression.GetRexpr()
		column := left
		if rightOK {
			peer = expression.GetLexpr()
			column = right
			operator = reverseOperator(operator)
		}
		if !planFilterConstant(peer, false) {
			return nil, false
		}
		return []PlanFilterTerm{{Column: column, Operator: operator}}, true
	case pgquery.A_Expr_Kind_AEXPR_OP_ANY:
		column, ok := convertColumnReference(sql, expression.GetLexpr().GetColumnRef())
		if !ok || operator != "=" || !planFilterConstant(expression.GetRexpr(), true) {
			return nil, false
		}
		return []PlanFilterTerm{{Column: column, Operator: "="}}, true
	case pgquery.A_Expr_Kind_AEXPR_IN, pgquery.A_Expr_Kind_AEXPR_BETWEEN:
		column, ok := convertColumnReference(sql, expression.GetLexpr().GetColumnRef())
		list := expression.GetRexpr().GetList()
		if !ok || list == nil || len(list.GetItems()) == 0 {
			return nil, false
		}
		for _, item := range list.GetItems() {
			if !planFilterConstant(item, false) {
				return nil, false
			}
		}
		if expression.GetKind() == pgquery.A_Expr_Kind_AEXPR_BETWEEN {
			operator = "BETWEEN"
		} else if operator == "=" {
			operator = "="
		} else {
			return nil, false
		}
		return []PlanFilterTerm{{Column: column, Operator: operator}}, true
	}
	return nil, false
}

func directPlanFilterOperator(operator string) bool {
	switch operator {
	case "=", "<", "<=", ">", ">=":
		return true
	}
	return false
}

func planFilterConstant(node *pgquery.Node, arrayAllowed bool) bool {
	if node == nil || node.GetParamRef() != nil || node.GetColumnRef() != nil {
		return false
	}
	if constant := node.GetAConst(); constant != nil {
		return !constant.GetIsnull()
	}
	if cast := node.GetTypeCast(); cast != nil {
		return planFilterConstant(cast.GetArg(), arrayAllowed)
	}
	if expression := node.GetAExpr(); expression != nil && expression.GetLexpr() == nil {
		operator := expressionOperator(expression)
		return (operator == "+" || operator == "-") && planFilterConstant(expression.GetRexpr(), false)
	}
	if arrayAllowed && node.GetAArrayExpr() != nil {
		items := node.GetAArrayExpr().GetElements()
		if len(items) == 0 {
			return false
		}
		for _, item := range items {
			if !planFilterConstant(item, false) {
				return false
			}
		}
		return true
	}
	return false
}
