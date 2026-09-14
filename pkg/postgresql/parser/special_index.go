package parser

import pgquery "github.com/pganalyze/pg_query_go/v6"

// Only AND preserves implication. Do not flatten OR, NOT, CASE, function
// arguments or nested query blocks into partial-index evidence.
func collectSpecialIndexConditions(sql string, node *pgquery.Node, clause string, block int) []Condition {
	if node == nil || (clause != "WHERE" && clause != "JOIN_ON") {
		return nil
	}
	if b := node.GetBoolExpr(); b != nil {
		if b.GetBoolop() != pgquery.BoolExprType_AND_EXPR {
			return nil
		}
		var result []Condition
		for _, arg := range b.GetArgs() {
			result = append(result, collectSpecialIndexConditions(sql, arg, clause, block)...)
		}
		return result
	}
	if n := node.GetNullTest(); n != nil && !n.GetArgisrow() {
		ref, ok := convertColumnReference(sql, n.GetArg().GetColumnRef())
		if !ok {
			return nil
		}
		ref.QueryBlockID = block
		op := "IS NULL"
		if n.GetNulltesttype() == pgquery.NullTestType_IS_NOT_NULL {
			op = "IS NOT NULL"
		}
		return []Condition{{Kind: ConditionPartialNull, Column: ref, QueryBlockID: block, Clause: clause, Operator: op, Location: ref.Location}}
	}
	e := node.GetAExpr()
	if e == nil || len(e.GetName()) != 1 {
		return nil
	}
	op := expressionOperator(e)
	if e.GetKind() == pgquery.A_Expr_Kind_AEXPR_LIKE || e.GetKind() == pgquery.A_Expr_Kind_AEXPR_ILIKE {
		if op != "~~" && op != "~~*" {
			return nil
		}
		ref, ok := convertColumnReference(sql, e.GetLexpr().GetColumnRef())
		value := e.GetRexpr().GetAConst()
		if !ok || value == nil || value.GetIsnull() || value.GetSval() == nil {
			return nil
		}
		ref.QueryBlockID = block
		return []Condition{{Kind: ConditionTrgmPattern, Column: ref, QueryBlockID: block, Clause: clause, Operator: op, Pattern: value.GetSval().GetSval(), Location: ref.Location}}
	}
	if e.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP || (op != "=" && op != "<" && op != "<=" && op != ">" && op != ">=") {
		return nil
	}
	var result []Condition
	for i, operand := range []*pgquery.Node{e.GetLexpr(), e.GetRexpr()} {
		other := e.GetRexpr()
		if i == 1 {
			other = e.GetLexpr()
		}
		// No unknown casts, function-valued operands or column/column type coercion.
		if other.GetParamRef() == nil && (other.GetAConst() == nil || other.GetAConst().GetIsnull()) {
			left, leftOK := specialIndexExpression(sql, operand, clause, block)
			right, rightOK := specialIndexExpression(sql, other, clause, block)
			if leftOK && rightOK && left.FunctionName == right.FunctionName {
				left.Operator, left.ExpressionPeer, left.PeerFunctionSchema = op, right.Column, right.FunctionSchema
				result = append(result, left)
			}
			continue
		}
		if fact, ok := specialIndexExpression(sql, operand, clause, block); ok {
			if other.GetAConst() != nil && other.GetAConst().GetSval() == nil {
				continue
			}
			fact.Operator = op
			result = append(result, fact)
			continue
		}
		if ref, ok := convertColumnReference(sql, operand.GetColumnRef()); ok {
			ref.QueryBlockID = block
			result = append(result, Condition{Kind: ConditionConjunctKey, Column: ref, QueryBlockID: block, Clause: clause, Operator: op, Location: ref.Location})
		}
	}
	return result
}

func specialIndexExpression(sql string, node *pgquery.Node, clause string, block int) (Condition, bool) {
	f := node.GetFuncCall()
	if f == nil || len(f.GetArgs()) != 1 || len(f.GetFuncname()) < 1 || len(f.GetFuncname()) > 2 || f.GetAggDistinct() || f.GetAggStar() || f.GetOver() != nil || f.GetAggFilter() != nil || len(f.GetAggOrder()) > 0 || f.GetFuncVariadic() {
		return Condition{}, false
	}
	ref, ok := convertColumnReference(sql, f.GetArgs()[0].GetColumnRef())
	if !ok {
		return Condition{}, false
	}
	ref.QueryBlockID = block
	names := f.GetFuncname()
	name := names[len(names)-1].GetString_().GetSval()
	schema := ""
	if len(names) == 2 {
		schema = names[0].GetString_().GetSval()
	}
	return Condition{Kind: ConditionIndexExpression, Column: ref, QueryBlockID: block, Clause: clause, FunctionSchema: schema, FunctionName: name, Location: ref.Location}, true
}
