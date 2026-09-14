package parser

import (
	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// QueryGroupingFactKind identifies a catalog-gated grouping review candidate.
type QueryGroupingFactKind string

const (
	// QueryGroupingRedundantEquality is a grouped column constrained by a
	// same-block direct equality to one non-NULL scalar literal.
	QueryGroupingRedundantEquality QueryGroupingFactKind = "REDUNDANT_GROUP_BY_EQUALITY"
	// QueryGroupingHavingRowFilter is a simple, non-aggregate HAVING
	// comparison whose columns are direct grouping keys.
	QueryGroupingHavingRowFilter QueryGroupingFactKind = "HAVING_ROW_FILTER_CANDIDATE"
)

// QueryGroupingFact retains one catalog-gated GROUP BY or HAVING review
// candidate in its owning query block. PredicateColumn is populated for the
// WHERE equality behind a redundant grouping candidate; PeerColumn is
// populated for a HAVING column-to-column comparison.
type QueryGroupingFact struct {
	Kind            QueryGroupingFactKind
	QueryBlockID    int
	Clause          string
	Column          ColumnReference
	PredicateColumn ColumnReference
	PeerColumn      ColumnReference
	Operator        string
	OperatorSchema  string
	ValueType       string
	ValueExplicit   bool
	Location        Location
}

func collectQueryGroupingReview(statement *Statement, message protoreflect.Message, block int) {
	selectNode, ok := message.Interface().(*pgquery.SelectStmt)
	if !ok || selectNode.GetOp() != pgquery.SetOperation_SETOP_NONE || groupingBlockHasOuterJoin(selectNode) {
		return
	}
	groupColumns, ordinary := groupingColumns(statement.SQL, selectNode.GetGroupClause(), block)
	if !ordinary || len(groupColumns) == 0 {
		return
	}

	if len(groupColumns) > 1 {
		for _, comparison := range groupingComparisons(statement.SQL, selectNode.GetWhereClause(), block, true) {
			if comparison.Operator != "=" || comparison.PeerColumn.Column.Value != "" {
				continue
			}
			for _, grouped := range groupColumns {
				if !possiblySameGroupingColumn(grouped, comparison.Column) {
					continue
				}
				statement.QueryGroupingFacts = append(statement.QueryGroupingFacts, QueryGroupingFact{
					Kind: QueryGroupingRedundantEquality, QueryBlockID: block, Clause: "GROUP_BY",
					Column: grouped, PredicateColumn: comparison.Column, Operator: comparison.Operator,
					OperatorSchema: comparison.OperatorSchema, ValueType: comparison.ValueType,
					ValueExplicit: comparison.ValueExplicit, Location: grouped.Location,
				})
			}
		}
	}

	for _, comparison := range groupingComparisons(statement.SQL, selectNode.GetHavingClause(), block, false) {
		if !groupingColumnPresent(groupColumns, comparison.Column) ||
			(comparison.PeerColumn.Column.Value != "" && !groupingColumnPresent(groupColumns, comparison.PeerColumn)) {
			continue
		}
		comparison.Kind = QueryGroupingHavingRowFilter
		comparison.Clause = "HAVING"
		statement.QueryGroupingFacts = append(statement.QueryGroupingFacts, comparison)
	}
}

func groupingColumns(sql string, nodes []*pgquery.Node, block int) ([]ColumnReference, bool) {
	if len(nodes) == 0 {
		return nil, false
	}
	columns := make([]ColumnReference, 0, len(nodes))
	for _, node := range nodes {
		column, ok := convertColumnReference(sql, node.GetColumnRef())
		if !ok {
			return nil, false
		}
		column.QueryBlockID = block
		columns = append(columns, column)
	}
	return columns, true
}

func groupingComparisons(sql string, node *pgquery.Node, block int, equalityOnly bool) []QueryGroupingFact {
	if node == nil {
		return nil
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if boolean.GetBoolop() != pgquery.BoolExprType_AND_EXPR {
			return nil
		}
		var result []QueryGroupingFact
		for _, argument := range boolean.GetArgs() {
			result = append(result, groupingComparisons(sql, argument, block, equalityOnly)...)
		}
		return result
	}
	expression := node.GetAExpr()
	if expression == nil || expression.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP {
		return nil
	}
	operatorSchema, operator, ok := groupingOperatorIdentity(expression)
	if !ok {
		return nil
	}
	if equalityOnly {
		if operator != "=" {
			return nil
		}
	} else if !groupingComparisonOperator(operator) {
		return nil
	}

	left, leftOK := groupingDirectColumn(sql, expression.GetLexpr(), block)
	right, rightOK := groupingDirectColumn(sql, expression.GetRexpr(), block)
	if leftOK && rightOK {
		return []QueryGroupingFact{{
			QueryBlockID: block, Column: left, PeerColumn: right,
			Operator: operator, OperatorSchema: operatorSchema, Location: left.Location,
		}}
	}
	if leftOK == rightOK {
		return nil
	}
	column, value := left, expression.GetRexpr()
	if !leftOK {
		column, value = right, expression.GetLexpr()
	}
	valueType, explicit, ok := groupingScalarType(value)
	if !ok {
		return nil
	}
	return []QueryGroupingFact{{
		QueryBlockID: block, Column: column, Operator: operator, OperatorSchema: operatorSchema,
		ValueType: valueType, ValueExplicit: explicit, Location: column.Location,
	}}
}

func groupingDirectColumn(sql string, node *pgquery.Node, block int) (ColumnReference, bool) {
	if node == nil || node.GetColumnRef() == nil {
		return ColumnReference{}, false
	}
	column, ok := convertColumnReference(sql, node.GetColumnRef())
	if ok {
		column.QueryBlockID = block
	}
	return column, ok
}

func groupingScalarType(node *pgquery.Node) (string, bool, bool) {
	if node == nil {
		return "", false, false
	}
	value := node
	for value.GetTypeCast() != nil {
		value = value.GetTypeCast().GetArg()
		if value == nil {
			return "", false, false
		}
	}
	if value.GetAConst() == nil || value.GetAConst().GetIsnull() {
		return "", false, false
	}
	valueType, explicit := comparisonValueType(node)
	return valueType, explicit, valueType != ""
}

func groupingOperatorIdentity(expression *pgquery.A_Expr) (string, string, bool) {
	names := expression.GetName()
	if len(names) == 1 && names[0].GetString_() != nil {
		return "", names[0].GetString_().GetSval(), true
	}
	if len(names) == 2 && names[0].GetString_() != nil && names[1].GetString_() != nil {
		return names[0].GetString_().GetSval(), names[1].GetString_().GetSval(), true
	}
	return "", "", false
}

func groupingComparisonOperator(operator string) bool {
	switch operator {
	case "=", "<>", "!=", "<", "<=", ">", ">=":
		return true
	default:
		return false
	}
}

func groupingColumnPresent(grouped []ColumnReference, candidate ColumnReference) bool {
	for _, column := range grouped {
		if possiblySameGroupingColumn(column, candidate) {
			return true
		}
	}
	return false
}

func possiblySameGroupingColumn(left, right ColumnReference) bool {
	if left.QueryBlockID != right.QueryBlockID || left.Column.Value == "" || left.Column.Value != right.Column.Value {
		return false
	}
	if left.Relation.Value != "" && right.Relation.Value != "" && left.Relation.Value != right.Relation.Value {
		return false
	}
	return left.Schema.Value == "" || right.Schema.Value == "" || left.Schema.Value == right.Schema.Value
}

func groupingBlockHasOuterJoin(node *pgquery.SelectStmt) bool {
	for _, from := range node.GetFromClause() {
		if groupingFromHasOuterJoin(from) {
			return true
		}
	}
	return false
}

func groupingFromHasOuterJoin(node *pgquery.Node) bool {
	if node == nil || node.GetJoinExpr() == nil {
		return false
	}
	join := node.GetJoinExpr()
	return join.GetJointype() != pgquery.JoinType_JOIN_INNER ||
		groupingFromHasOuterJoin(join.GetLarg()) || groupingFromHasOuterJoin(join.GetRarg())
}
