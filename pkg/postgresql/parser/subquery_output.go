package parser

import pgquery "github.com/pganalyze/pg_query_go/v6"

type subLinkKey struct {
	block, offset int
}

// NotInSubqueryOutputColumns returns a copy of the complete, direct-column
// projection of this NOT IN condition's subquery. False means output provenance
// or null preservation is unproven, not that the output is nullable. Correlated
// filters are allowed; column resolution must stay in the returned query block.
// This evidence is intentionally not serialized with Statement.
func (statement *Statement) NotInSubqueryOutputColumns(condition Condition) ([]ColumnReference, bool) {
	if statement == nil || condition.Kind != ConditionNotInSubquery {
		return nil, false
	}
	columns := statement.notInOutputs[subLinkKey{condition.QueryBlockID, condition.Location.StartOffset}]
	return append([]ColumnReference(nil), columns...), len(columns) > 0
}

// NotInSubqueryNonNullInputs returns the direct output columns that still need
// catalog non-null proof. A known empty slice proves all outputs non-null from
// constants or built-in COALESCE fallbacks. False means output nullability is
// unproven. The returned slice is caller-owned and preserves query-block scope.
func (statement *Statement) NotInSubqueryNonNullInputs(condition Condition) ([]ColumnReference, bool) {
	if statement == nil || condition.Kind != ConditionNotInSubquery {
		return nil, false
	}
	columns, ok := statement.notInNonNullInputs[subLinkKey{condition.QueryBlockID, condition.Location.StartOffset}]
	return append([]ColumnReference(nil), columns...), ok
}

func collectNotInOutputs(statement *Statement, links map[subLinkKey]*pgquery.SubLink, blocks map[*pgquery.SelectStmt]int) {
	for _, condition := range statement.Conditions {
		if condition.Kind != ConditionNotInSubquery {
			continue
		}
		key := subLinkKey{condition.QueryBlockID, condition.Location.StartOffset}
		link := links[key]
		if link == nil {
			continue
		}
		query := link.GetSubselect().GetSelectStmt()
		block, ok := blocks[query]
		if !ok || query == nil || query.GetOp() != pgquery.SetOperation_SETOP_NONE ||
			len(query.GetValuesLists()) != 0 || len(query.GetFromClause()) == 0 ||
			len(query.GetGroupClause()) != 0 {
			continue
		}
		safe := true
		for _, source := range query.GetFromClause() {
			if !nullPreservingOutputSource(source) {
				safe = false
				break
			}
		}
		if !safe {
			continue
		}
		width := 1
		if row := link.GetTestexpr().GetRowExpr(); row != nil {
			width = len(row.GetArgs())
		}
		if width == 0 || len(query.GetTargetList()) != width {
			continue
		}
		columns := make([]ColumnReference, 0, width)
		allDirect := true
		for _, target := range query.GetTargetList() {
			value := target.GetResTarget().GetVal()
			ref, direct := convertColumnReference(statement.SQL, value.GetColumnRef())
			if !direct {
				allDirect = false
				if syntacticallyNonNullOutput(value) {
					continue
				}
				safe = false
				break
			}
			ref.QueryBlockID = block
			columns = append(columns, ref)
		}
		if safe {
			if statement.notInNonNullInputs == nil {
				statement.notInNonNullInputs = make(map[subLinkKey][]ColumnReference)
			}
			statement.notInNonNullInputs[key] = columns
			if allDirect {
				if statement.notInOutputs == nil {
					statement.notInOutputs = make(map[subLinkKey][]ColumnReference)
				}
				statement.notInOutputs[key] = columns
			}
		}
	}
}

func syntacticallyNonNullOutput(node *pgquery.Node) bool {
	if constant := node.GetAConst(); constant != nil {
		return !constant.GetIsnull()
	}
	// COALESCE is a dedicated AST node, not an arbitrary function that could
	// return NULL. A NULL fallback, cast, parameter or user function is no proof.
	if expression := node.GetCoalesceExpr(); expression != nil {
		for _, argument := range expression.GetArgs() {
			if syntacticallyNonNullOutput(argument) {
				return true
			}
		}
	}
	return false
}

func nullPreservingOutputSource(node *pgquery.Node) bool {
	if relation := node.GetRangeVar(); relation != nil {
		return len(relation.GetAlias().GetColnames()) == 0
	}
	if join := node.GetJoinExpr(); join != nil {
		// No inference through null extension, merged USING columns, or join aliases.
		return join.GetJointype() == pgquery.JoinType_JOIN_INNER && !join.GetIsNatural() &&
			len(join.GetUsingClause()) == 0 && join.GetAlias() == nil &&
			nullPreservingOutputSource(join.GetLarg()) && nullPreservingOutputSource(join.GetRarg())
	}
	// Derived, CTE (rejected by the binder/catalog proof), function, VALUES, and
	// other sources must not borrow a coincidentally named physical column.
	return false
}
