package parser

import pgquery "github.com/pganalyze/pg_query_go/v6"

// Track only a column's own positive integer increment/decrement in the same
// output position. A different source column or an unknown projection cannot
// establish monotonic progress for the column tested by the guard.
func recursiveStepDirections(cte *pgquery.CommonTableExpr, seed, recursive *pgquery.SelectStmt, aliases map[string]bool, unqualified bool) map[string]int {
	if len(aliases) != 1 {
		return nil
	}
	for _, from := range recursive.GetFromClause() {
		if recursiveColumnAliasesChanged(from, cte.GetCtename()) {
			return nil
		}
	}
	for seed != nil && seed.GetOp() != pgquery.SetOperation_SETOP_NONE {
		seed = seed.GetLarg()
	}
	if seed == nil || len(seed.GetTargetList()) != len(recursive.GetTargetList()) {
		return nil
	}
	names := make([]string, len(recursive.GetTargetList()))
	nameCounts := make(map[string]int)
	for index, target := range seed.GetTargetList() {
		value := target.GetResTarget().GetVal()
		if columnHasStar(value.GetColumnRef()) || columnHasStar(recursive.GetTargetList()[index].GetResTarget().GetVal().GetColumnRef()) {
			return nil
		}
		if index < len(cte.GetAliascolnames()) {
			names[index] = cte.GetAliascolnames()[index].GetString_().GetSval()
		} else {
			names[index] = target.GetResTarget().GetName()
			if names[index] == "" {
				fields := value.GetColumnRef().GetFields()
				if len(fields) > 0 {
					names[index] = fields[len(fields)-1].GetString_().GetSval()
				}
			}
		}
		nameCounts[names[index]]++
	}
	directions := make(map[string]int)
	for index, target := range recursive.GetTargetList() {
		name := names[index]
		if name == "" || nameCounts[name] != 1 {
			continue
		}
		expression := target.GetResTarget().GetVal().GetAExpr()
		if expression == nil || expression.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP {
			continue
		}
		operator := expressionOperator(expression)
		if operator != "+" && operator != "-" {
			continue
		}
		column, step := expression.GetLexpr().GetColumnRef(), expression.GetRexpr()
		if column == nil && operator == "+" {
			column, step = expression.GetRexpr().GetColumnRef(), expression.GetLexpr()
		}
		amount, known := integerNodeValue(step)
		if !known || amount <= 0 || recursiveColumnName(column, aliases, unqualified) != name {
			continue
		}
		direction := 1
		if operator == "-" {
			direction = -1
		}
		directions[name] = direction
	}
	return directions
}

func recursiveColumnName(column *pgquery.ColumnRef, aliases map[string]bool, unqualified bool) string {
	fields := column.GetFields()
	if len(fields) == 1 && unqualified {
		return fields[0].GetString_().GetSval()
	}
	if len(fields) == 2 && aliases[fields[0].GetString_().GetSval()] {
		return fields[1].GetString_().GetSval()
	}
	return ""
}

func recursiveColumnAliasesChanged(node *pgquery.Node, name string) bool {
	if relation := node.GetRangeVar(); relation != nil && relation.GetSchemaname() == "" && relation.GetRelname() == name {
		return len(relation.GetAlias().GetColnames()) > 0
	}
	if join := node.GetJoinExpr(); join != nil {
		return recursiveColumnAliasesChanged(join.GetLarg(), name) || recursiveColumnAliasesChanged(join.GetRarg(), name)
	}
	return false
}
