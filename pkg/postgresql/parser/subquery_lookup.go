package parser

import pgquery "github.com/pganalyze/pg_query_go/v6"

func collectSubqueryLookupConditions(sql string, node *pgquery.Node, clause string, block int) []Condition {
	if node == nil || (clause != "WHERE" && clause != "JOIN_ON") {
		return nil
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if boolean.GetBoolop() != pgquery.BoolExprType_AND_EXPR && boolean.GetBoolop() != pgquery.BoolExprType_OR_EXPR {
			return nil
		}
		var result []Condition
		for _, argument := range boolean.GetArgs() {
			result = append(result, collectSubqueryLookupConditions(sql, argument, clause, block)...)
		}
		return result
	}
	subLink := node.GetSubLink()
	if subLink == nil || subLink.GetSubLinkType() != pgquery.SubLinkType_ANY_SUBLINK || subLink.GetSubselect().GetSelectStmt() == nil {
		return nil
	}
	// IN has no explicit operator name. A schema-qualified operator is not
	// proof of ordinary equality semantics.
	operator := subLinkOperator(subLink)
	if len(subLink.GetOperName()) > 1 || (operator != "" && operator != "=") {
		return nil
	}
	column, ok := convertColumnReference(sql, subLink.GetTestexpr().GetColumnRef())
	if !ok || columnHasStar(subLink.GetTestexpr().GetColumnRef()) {
		return nil
	}
	column.QueryBlockID = block
	return []Condition{{Kind: ConditionSubqueryLookup, QueryBlockID: block, Clause: clause, Column: column, Operator: "=", Location: column.Location}}
}
