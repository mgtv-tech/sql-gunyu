package parser

import (
	"sort"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// QueryJoinFactKind identifies catalog-backed query and join review evidence.
type QueryJoinFactKind string

const (
	// QueryJoinOuter records an outer join and WHERE predicates that syntactically
	// reject NULL-extended rows from one or more of its nullable relations.
	QueryJoinOuter QueryJoinFactKind = "OUTER_JOIN"
	// QueryJoinNatural records a NATURAL join whose current implicit keys require
	// complete catalogs for both inputs.
	QueryJoinNatural QueryJoinFactKind = "NATURAL_JOIN"
	// QueryJoinUnusedOuter records a directly nullable outer-join relation and
	// all references that can affect whether removing it preserves semantics.
	QueryJoinUnusedOuter QueryJoinFactKind = "UNUSED_OUTER_JOIN"
	// QueryJoinLimitOrder records query-block-local pagination and ORDER BY keys.
	QueryJoinLimitOrder QueryJoinFactKind = "LIMIT_ORDER"
	// QueryJoinDistinct records an ordinary SELECT DISTINCT projection.
	QueryJoinDistinct QueryJoinFactKind = "DISTINCT"
)

// QueryJoinPredicate is a direct, unqualified-operator column equality retained
// for join multiplicity proofs. It does not by itself prove operator semantics.
type QueryJoinPredicate struct {
	Left     ColumnReference
	Right    ColumnReference
	Operator string
	Location Location
}

// QueryJoinNullPredicate is a syntactic null-rejection candidate. The optimizer
// must bind its column and validate built-in type/operator semantics before use.
type QueryJoinNullPredicate struct {
	Column        ColumnReference
	Peer          ColumnReference
	Operator      string
	ValueType     string
	ValueExplicit bool
	Clause        string
	Location      Location
}

// QueryJoinFact retains only query-block-scoped source evidence needed by the
// catalog-backed query/join rules. Complex or derived relation inputs are marked
// incomplete so absence of metadata cannot become a proof.
type QueryJoinFact struct {
	Kind                  QueryJoinFactKind
	QueryBlockID          int
	Clause                string
	JoinType              string
	Relation              RelationRef
	LeftRelations         []RelationRef
	RightRelations        []RelationRef
	NullableRelations     []RelationRef
	PreservedRelations    []RelationRef
	JoinPredicates        []QueryJoinPredicate
	NullRejecting         []QueryJoinNullPredicate
	References            []ColumnReference
	Columns               []ColumnReference
	RelationsComplete     bool
	ExpressionsComplete   bool
	RelationReferenced    bool
	HasUnqualifiedStar    bool
	HasPagination         bool
	ProjectionIncludesAll bool
	Location              Location
}

func collectQueryJoinReview(statement *Statement, message protoreflect.Message, queryBlockID int) {
	if statement == nil || !message.IsValid() {
		return
	}
	selectNode, ok := message.Interface().(*pgquery.SelectStmt)
	if !ok || selectNode == nil || selectNode.GetOp() != pgquery.SetOperation_SETOP_NONE {
		return
	}
	collectSelectQueryJoinReview(statement, selectNode, queryBlockID)
}

func collectSelectQueryJoinReview(statement *Statement, selectNode *pgquery.SelectStmt, block int) {
	var relations []RelationRef
	relationsComplete := true
	for _, from := range selectNode.GetFromClause() {
		fromRelations, complete := queryJoinRelations(statement.SQL, from, block)
		relations = append(relations, fromRelations...)
		relationsComplete = relationsComplete && complete
		collectJoinTreeReview(statement, selectNode, from, block)
	}

	if queryJoinHasPagination(selectNode) && len(selectNode.GetSortClause()) > 0 {
		columns, complete := queryJoinSortColumns(statement.SQL, selectNode.GetSortClause(), block)
		// DISTINCT/GROUP/HAVING can define output-row identity independently of
		// base relation keys. Potentially row-expanding target expressions (for
		// example SRFs) also invalidate a base-row uniqueness proof.
		complete = complete && len(selectNode.GetDistinctClause()) == 0 && len(selectNode.GetGroupClause()) == 0 && selectNode.GetHavingClause() == nil &&
			queryJoinPaginationTargetsSimple(selectNode.GetTargetList()) && !queryJoinSortUsesOutputAlias(selectNode)
		statement.QueryJoinFacts = append(statement.QueryJoinFacts, QueryJoinFact{
			Kind: QueryJoinLimitOrder, QueryBlockID: block, Clause: "ORDER_BY",
			LeftRelations: append([]RelationRef(nil), relations...), RelationsComplete: relationsComplete,
			Columns: columns, ExpressionsComplete: complete, HasPagination: true,
			Location: queryJoinFirstLocation(columns, statement.Location),
		})
	}
	if len(selectNode.GetDistinctClause()) > 0 && !hasDistinctOn(selectNode.GetDistinctClause()) {
		columns, all, complete := queryJoinTargetColumns(statement.SQL, selectNode.GetTargetList(), block)
		complete = complete && len(selectNode.GetGroupClause()) == 0 && selectNode.GetHavingClause() == nil
		statement.QueryJoinFacts = append(statement.QueryJoinFacts, QueryJoinFact{
			Kind: QueryJoinDistinct, QueryBlockID: block, Clause: "SELECT",
			LeftRelations: append([]RelationRef(nil), relations...), RelationsComplete: relationsComplete,
			Columns: columns, ProjectionIncludesAll: all, ExpressionsComplete: complete,
			Location: queryJoinFirstLocation(columns, statement.Location),
		})
	}
}

func collectJoinTreeReview(statement *Statement, selectNode *pgquery.SelectStmt, node *pgquery.Node, block int) {
	if node == nil || node.GetJoinExpr() == nil {
		return
	}
	join := node.GetJoinExpr()
	left, leftComplete := queryJoinRelations(statement.SQL, join.GetLarg(), block)
	right, rightComplete := queryJoinRelations(statement.SQL, join.GetRarg(), block)
	joinType := queryJoinType(join.GetJointype())
	location := queryJoinRelationLocation(right, statement.Location)
	predicates := queryJoinEqualities(statement.SQL, join.GetQuals(), block)

	if join.GetIsNatural() {
		statement.QueryJoinFacts = append(statement.QueryJoinFacts, QueryJoinFact{
			Kind: QueryJoinNatural, QueryBlockID: block, Clause: "JOIN", JoinType: joinType,
			LeftRelations: left, RightRelations: right, RelationsComplete: leftComplete && rightComplete,
			Location: location,
		})
	}

	nullable, preserved := queryJoinOuterSides(joinType, left, right)
	if len(nullable) > 0 {
		rejecting := queryJoinNullRejecting(statement.SQL, selectNode.GetWhereClause(), block)
		statement.QueryJoinFacts = append(statement.QueryJoinFacts, QueryJoinFact{
			Kind: QueryJoinOuter, QueryBlockID: block, Clause: "WHERE", JoinType: joinType,
			LeftRelations: left, RightRelations: right, NullableRelations: nullable,
			PreservedRelations: preserved, RelationsComplete: leftComplete && rightComplete,
			JoinPredicates: predicates, NullRejecting: rejecting, Location: location,
		})

		var candidate RelationRef
		candidateComplete := false
		switch joinType {
		case "LEFT":
			if len(right) == 1 && rightComplete && join.GetRarg().GetRangeVar() != nil {
				candidate, candidateComplete = right[0], true
			}
		case "RIGHT":
			if len(left) == 1 && leftComplete && join.GetLarg().GetRangeVar() != nil {
				candidate, candidateComplete = left[0], true
			}
		}
		if candidateComplete && join.GetAlias() == nil {
			references, referenced, star := queryJoinExternalReferences(statement.SQL, selectNode, join, candidate, block)
			referenced = referenced || len(selectNode.GetLockingClause()) > 0
			statement.QueryJoinFacts = append(statement.QueryJoinFacts, QueryJoinFact{
				Kind: QueryJoinUnusedOuter, QueryBlockID: block, Clause: "JOIN", JoinType: joinType,
				Relation: candidate, LeftRelations: left, RightRelations: right,
				JoinPredicates: predicates, References: references, RelationsComplete: leftComplete && rightComplete,
				RelationReferenced: referenced, HasUnqualifiedStar: star, Location: candidate.Location,
			})
		}
	}
	collectJoinTreeReview(statement, selectNode, join.GetLarg(), block)
	collectJoinTreeReview(statement, selectNode, join.GetRarg(), block)
}

func queryJoinType(joinType pgquery.JoinType) string {
	switch joinType {
	case pgquery.JoinType_JOIN_LEFT:
		return "LEFT"
	case pgquery.JoinType_JOIN_RIGHT:
		return "RIGHT"
	case pgquery.JoinType_JOIN_FULL:
		return "FULL"
	default:
		return "INNER"
	}
}

func queryJoinRelations(sql string, node *pgquery.Node, block int) ([]RelationRef, bool) {
	if node == nil {
		return nil, false
	}
	if relation := node.GetRangeVar(); relation != nil {
		result := convertRangeVar(sql, relation)
		result.QueryBlockID = block
		// A relation alias column list replaces the externally visible catalog
		// column names, which this evidence model intentionally does not remap.
		complete := relation.GetAlias() == nil || len(relation.GetAlias().GetColnames()) == 0
		return []RelationRef{result}, complete
	}
	if join := node.GetJoinExpr(); join != nil && join.GetAlias() == nil {
		left, leftComplete := queryJoinRelations(sql, join.GetLarg(), block)
		right, rightComplete := queryJoinRelations(sql, join.GetRarg(), block)
		return append(left, right...), leftComplete && rightComplete
	}
	return nil, false
}

func queryJoinOuterSides(joinType string, left, right []RelationRef) (nullable, preserved []RelationRef) {
	switch joinType {
	case "LEFT":
		return append([]RelationRef(nil), right...), append([]RelationRef(nil), left...)
	case "RIGHT":
		return append([]RelationRef(nil), left...), append([]RelationRef(nil), right...)
	case "FULL":
		nullable = append(nullable, left...)
		nullable = append(nullable, right...)
		return nullable, nil
	default:
		return nil, nil
	}
}

func queryJoinEqualities(sql string, node *pgquery.Node, block int) []QueryJoinPredicate {
	if node == nil {
		return nil
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if boolean.GetBoolop() != pgquery.BoolExprType_AND_EXPR {
			return nil
		}
		var result []QueryJoinPredicate
		for _, arg := range boolean.GetArgs() {
			result = append(result, queryJoinEqualities(sql, arg, block)...)
		}
		return result
	}
	expression := node.GetAExpr()
	if expression == nil || expression.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP ||
		((len(expression.GetName()) != 1 || expressionOperator(expression) != "=") &&
			(!queryJoinExplicitPGCatalogOperator(expression) || queryJoinOperatorSymbol(expression) != "=")) {
		return nil
	}
	left, leftOK := convertColumnReference(sql, expression.GetLexpr().GetColumnRef())
	right, rightOK := convertColumnReference(sql, expression.GetRexpr().GetColumnRef())
	if !leftOK || !rightOK {
		return nil
	}
	left.QueryBlockID, right.QueryBlockID = block, block
	return []QueryJoinPredicate{{Left: left, Right: right, Operator: queryJoinReviewOperator(expression), Location: left.Location}}
}

func queryJoinNullRejecting(sql string, node *pgquery.Node, block int) []QueryJoinNullPredicate {
	byRelation := queryJoinNullRejectingMap(sql, node, block)
	keys := make([]string, 0, len(byRelation))
	for key := range byRelation {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]QueryJoinNullPredicate, 0, len(keys))
	for _, key := range keys {
		result = append(result, byRelation[key])
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Location.StartOffset < result[j].Location.StartOffset })
	return result
}

func queryJoinNullRejectingMap(sql string, node *pgquery.Node, block int) map[string]QueryJoinNullPredicate {
	if node == nil {
		return nil
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if len(boolean.GetArgs()) == 0 {
			return nil
		}
		if boolean.GetBoolop() == pgquery.BoolExprType_NOT_EXPR {
			if len(boolean.GetArgs()) != 1 {
				return nil
			}
			null := boolean.GetArgs()[0].GetNullTest()
			if null == nil || null.GetArgisrow() || null.GetNulltesttype() != pgquery.NullTestType_IS_NULL {
				return nil
			}
			column, ok := convertColumnReference(sql, null.GetArg().GetColumnRef())
			if !ok {
				return nil
			}
			column.QueryBlockID = block
			fact := QueryJoinNullPredicate{Column: column, Operator: "IS NOT NULL", Clause: "WHERE", Location: column.Location}
			return map[string]QueryJoinNullPredicate{queryJoinColumnRelationKey(column): fact}
		}
		first := queryJoinNullRejectingMap(sql, boolean.GetArgs()[0], block)
		result := make(map[string]QueryJoinNullPredicate, len(first))
		for key, fact := range first {
			result[key] = fact
		}
		for _, arg := range boolean.GetArgs()[1:] {
			next := queryJoinNullRejectingMap(sql, arg, block)
			if boolean.GetBoolop() == pgquery.BoolExprType_OR_EXPR {
				for key, fact := range result {
					if peer, exists := next[key]; !exists || !queryJoinSameNullProof(fact, peer) {
						delete(result, key)
					}
				}
			} else {
				for key, fact := range next {
					if _, exists := result[key]; !exists {
						result[key] = fact
					}
				}
			}
		}
		return result
	}
	if null := node.GetNullTest(); null != nil && !null.GetArgisrow() && null.GetNulltesttype() == pgquery.NullTestType_IS_NOT_NULL {
		if column, ok := convertColumnReference(sql, null.GetArg().GetColumnRef()); ok {
			column.QueryBlockID = block
			fact := QueryJoinNullPredicate{Column: column, Operator: "IS NOT NULL", Clause: "WHERE", Location: column.Location}
			return map[string]QueryJoinNullPredicate{queryJoinColumnRelationKey(column): fact}
		}
		return nil
	}
	expression := node.GetAExpr()
	if expression == nil || !queryJoinStrictOperator(expression) {
		return nil
	}
	operator := queryJoinReviewOperator(expression)
	result := map[string]QueryJoinNullPredicate{}
	operands := []*pgquery.Node{expression.GetLexpr(), expression.GetRexpr()}
	for index, operand := range operands {
		column, ok := convertColumnReference(sql, operand.GetColumnRef())
		if !ok {
			continue
		}
		column.QueryBlockID = block
		other := operands[1-index]
		peer, _ := convertColumnReference(sql, other.GetColumnRef())
		peer.QueryBlockID = block
		valueType, explicit := comparisonValueType(other)
		key := queryJoinColumnRelationKey(column)
		result[key] = QueryJoinNullPredicate{
			Column: column, Peer: peer, Operator: operator, ValueType: valueType,
			ValueExplicit: explicit, Clause: "WHERE", Location: column.Location,
		}
	}
	return result
}

// OR requires every branch's catalog proof, not merely a shared relation name.
// Equal signatures can share one catalog check; different signatures degrade.
func queryJoinSameNullProof(left, right QueryJoinNullPredicate) bool {
	if left.Operator == "IS NOT NULL" && right.Operator == "IS NOT NULL" {
		return true
	}
	return left.Operator == right.Operator && left.ValueType == right.ValueType && left.ValueExplicit == right.ValueExplicit &&
		queryJoinSameColumnName(left.Column, right.Column) && queryJoinSameColumnName(left.Peer, right.Peer)
}

func queryJoinSameColumnName(left, right ColumnReference) bool {
	return left.QueryBlockID == right.QueryBlockID && left.Schema.Value == right.Schema.Value &&
		left.Relation.Value == right.Relation.Value && left.Column.Value == right.Column.Value
}

func queryJoinStrictOperator(expression *pgquery.A_Expr) bool {
	if expression == nil || (len(expression.GetName()) != 1 && !queryJoinExplicitPGCatalogOperator(expression)) {
		return false
	}
	operator := queryJoinOperatorSymbol(expression)
	switch expression.GetKind() {
	case pgquery.A_Expr_Kind_AEXPR_OP:
		switch operator {
		case "=", "<>", "!=", "<", "<=", ">", ">=":
			return true
		}
	case pgquery.A_Expr_Kind_AEXPR_LIKE, pgquery.A_Expr_Kind_AEXPR_ILIKE:
		return operator == "~~" || operator == "!~~" || operator == "~~*" || operator == "!~~*"
	case pgquery.A_Expr_Kind_AEXPR_IN, pgquery.A_Expr_Kind_AEXPR_BETWEEN, pgquery.A_Expr_Kind_AEXPR_NOT_BETWEEN:
		return true
	}
	return false
}

func queryJoinReviewOperator(expression *pgquery.A_Expr) string {
	operator := queryJoinOperatorSymbol(expression)
	if queryJoinExplicitPGCatalogOperator(expression) {
		return "pg_catalog." + operator
	}
	return operator
}

func queryJoinOperatorSymbol(expression *pgquery.A_Expr) string {
	if queryJoinExplicitPGCatalogOperator(expression) {
		return expression.GetName()[1].GetString_().GetSval()
	}
	return expressionOperator(expression)
}

func queryJoinExplicitPGCatalogOperator(expression *pgquery.A_Expr) bool {
	return expression != nil && len(expression.GetName()) == 2 &&
		expression.GetName()[0].GetString_().GetSval() == "pg_catalog"
}

func queryJoinColumnRelationKey(column ColumnReference) string {
	key := column.Schema.Value + "\x00" + column.Relation.Value
	if column.Relation.Value == "" {
		key += "\x00" + column.Column.Value
	}
	return key
}

func queryJoinExternalReferences(sql string, selectNode *pgquery.SelectStmt, own *pgquery.JoinExpr, candidate RelationRef, block int) ([]ColumnReference, bool, bool) {
	var references []ColumnReference
	referenced, unqualifiedStar := false, false
	qualifier := candidate.Alias.Value
	if qualifier == "" {
		qualifier = candidate.Name.Value
	}
	visit := func(node *pgquery.Node) {
		if node != nil {
			walkConditionMessage(node.ProtoReflect(), false, func(message protoreflect.Message, _ bool) {
				switch message.Interface().(type) {
				case *pgquery.SubLink, *pgquery.RangeSubselect:
					// Correlated nested references need lexical binding beyond this
					// local proof. Their absence must never imply an unused input.
					referenced = true
				case *pgquery.JoinExpr:
					join := message.Interface().(*pgquery.JoinExpr)
					if join != own && (join.GetIsNatural() || len(join.GetUsingClause()) > 0 || join.GetAlias() != nil) {
						referenced = true
					}
				}
			})
		}
		queryJoinWalkOwn(node, own.GetQuals(), func(column *pgquery.ColumnRef) {
			if columnHasStar(column) {
				parts := column.GetFields()
				if len(parts) == 1 {
					unqualifiedStar, referenced = true, true
				} else if parts[len(parts)-2].GetString_().GetSval() == qualifier {
					referenced = true
				}
				return
			}
			ref, ok := convertColumnReference(sql, column)
			if !ok {
				return
			}
			ref.QueryBlockID = block
			references = append(references, ref)
			if ref.Relation.Value == qualifier || ref.Relation.Value == "" && ref.Column.Value == qualifier {
				referenced = true
			}
		})
	}
	for _, target := range selectNode.GetTargetList() {
		visit(target)
	}
	visit(selectNode.GetWhereClause())
	visit(selectNode.GetHavingClause())
	visit(selectNode.GetLimitCount())
	visit(selectNode.GetLimitOffset())
	for _, distinct := range selectNode.GetDistinctClause() {
		visit(distinct)
	}
	for _, window := range selectNode.GetWindowClause() {
		visit(window)
	}
	for _, group := range selectNode.GetGroupClause() {
		visit(group)
	}
	for _, sort := range selectNode.GetSortClause() {
		visit(sort)
	}
	for _, from := range selectNode.GetFromClause() {
		visit(from)
	}
	sort.SliceStable(references, func(i, j int) bool { return references[i].Location.StartOffset < references[j].Location.StartOffset })
	return references, referenced, unqualifiedStar
}

func queryJoinWalkOwn(node *pgquery.Node, skip *pgquery.Node, visit func(*pgquery.ColumnRef)) {
	if node == nil || node == skip {
		return
	}
	queryJoinWalkMessage(node.ProtoReflect(), true, skip, visit)
}

func queryJoinWalkMessage(message protoreflect.Message, root bool, skip *pgquery.Node, visit func(*pgquery.ColumnRef)) {
	if !message.IsValid() {
		return
	}
	if !root {
		switch message.Interface().(type) {
		case *pgquery.SelectStmt, *pgquery.InsertStmt, *pgquery.UpdateStmt, *pgquery.DeleteStmt, *pgquery.MergeStmt:
			return
		}
	}
	if column, ok := message.Interface().(*pgquery.ColumnRef); ok {
		visit(column)
		return
	}
	fields := message.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if !message.Has(field) || field.Kind() != protoreflect.MessageKind {
			continue
		}
		value := message.Get(field)
		if field.IsList() {
			for j := 0; j < value.List().Len(); j++ {
				child := value.List().Get(j).Message()
				if child.Interface() == skip {
					continue
				}
				queryJoinWalkMessage(child, false, skip, visit)
			}
		} else {
			child := value.Message()
			if child.Interface() != skip {
				queryJoinWalkMessage(child, false, skip, visit)
			}
		}
	}
}

func queryJoinHasPagination(node *pgquery.SelectStmt) bool {
	if node == nil {
		return false
	}
	if count := node.GetLimitCount(); count != nil {
		constant := count.GetAConst()
		if constant == nil {
			return true
		}
		if !constant.GetIsnull() {
			value, known := integerConstantValue(constant)
			return !known || value > 0
		}
	}
	if offset := node.GetLimitOffset(); offset != nil {
		constant := offset.GetAConst()
		if constant == nil || constant.GetIsnull() {
			return constant == nil
		}
		value, known := integerConstantValue(constant)
		return !known || value > 0
	}
	return false
}

func queryJoinSortUsesOutputAlias(node *pgquery.SelectStmt) bool {
	aliases := make(map[string]bool)
	for _, item := range node.GetTargetList() {
		if target := item.GetResTarget(); target != nil && target.GetName() != "" {
			aliases[target.GetName()] = true
		}
	}
	for _, item := range node.GetSortClause() {
		column := item.GetSortBy().GetNode().GetColumnRef()
		if column != nil && len(column.GetFields()) == 1 && aliases[column.GetFields()[0].GetString_().GetSval()] {
			return true
		}
	}
	return false
}

func queryJoinPaginationTargetsSimple(targets []*pgquery.Node) bool {
	if len(targets) == 0 {
		return false
	}
	for _, item := range targets {
		target := item.GetResTarget()
		if target == nil || target.GetVal() == nil {
			return false
		}
		value := target.GetVal()
		if value.GetColumnRef() != nil || value.GetAConst() != nil {
			continue
		}
		return false
	}
	return true
}

func queryJoinSortColumns(sql string, sorts []*pgquery.Node, block int) ([]ColumnReference, bool) {
	columns := make([]ColumnReference, 0, len(sorts))
	complete := len(sorts) > 0
	for _, item := range sorts {
		sortBy := item.GetSortBy()
		column, ok := convertColumnReference(sql, sortBy.GetNode().GetColumnRef())
		if !ok || sortBy.GetSortbyDir() == pgquery.SortByDir_SORTBY_USING {
			complete = false
			continue
		}
		column.QueryBlockID = block
		columns = append(columns, column)
	}
	return columns, complete
}

func queryJoinTargetColumns(sql string, targets []*pgquery.Node, block int) ([]ColumnReference, bool, bool) {
	var columns []ColumnReference
	all, complete := false, len(targets) > 0
	for _, item := range targets {
		target := item.GetResTarget()
		if target == nil || target.GetVal() == nil {
			complete = false
			continue
		}
		columnNode := target.GetVal().GetColumnRef()
		if columnHasStar(columnNode) {
			all = true
			continue
		}
		column, ok := convertColumnReference(sql, columnNode)
		if !ok {
			complete = false
			continue
		}
		column.QueryBlockID = block
		columns = append(columns, column)
	}
	return columns, all, complete
}

func queryJoinFirstLocation(columns []ColumnReference, fallback Location) Location {
	if len(columns) > 0 {
		return columns[0].Location
	}
	return fallback
}

func queryJoinRelationLocation(relations []RelationRef, fallback Location) Location {
	if len(relations) > 0 {
		return relations[0].Location
	}
	return fallback
}
