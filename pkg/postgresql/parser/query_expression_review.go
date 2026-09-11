package parser

import (
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// QueryExpressionFactKind identifies source evidence used by expression and
// query-style review rules.
type QueryExpressionFactKind string

const (
	// QueryExpressionORScalarArray records a same-column equality OR chain.
	QueryExpressionORScalarArray QueryExpressionFactKind = "OR_SCALAR_ARRAY"
	// QueryExpressionMixedJoin records comma and explicit JOIN syntax in one block.
	QueryExpressionMixedJoin QueryExpressionFactKind = "MIXED_JOIN_SYNTAX"
	// QueryExpressionDuplicateAlias records a repeated explicit output alias.
	QueryExpressionDuplicateAlias QueryExpressionFactKind = "DUPLICATE_OUTPUT_ALIAS"
	// QueryExpressionDateLiteral records an untyped string comparison candidate.
	QueryExpressionDateLiteral QueryExpressionFactKind = "DATE_LITERAL_IMPLICIT_CAST"
	// QueryExpressionCountColumn records a direct-column count call.
	QueryExpressionCountColumn QueryExpressionFactKind = "COUNT_COLUMN"
	// QueryExpressionSumResult records a direct-column sum call.
	QueryExpressionSumResult QueryExpressionFactKind = "SUM_RESULT"
	// QueryExpressionAggregateScope records grouping context for aggregate-level resolution.
	QueryExpressionAggregateScope QueryExpressionFactKind = "AGGREGATE_SCOPE"
)

// QueryExpressionFact retains source-scoped expression evidence without
// resolving PostgreSQL operators, functions, or physical column identities.
type QueryExpressionFact struct {
	Kind               QueryExpressionFactKind
	QueryBlockID       int
	Clause             string
	Column             ColumnReference
	Operator           string
	OperatorSchema     string
	FunctionSchema     string
	FunctionName       string
	Alias              Identifier
	OperandTypes       []string
	EmptyInputPossible bool
	AggregateFilter    bool
	AggregateOrder     bool
	NamespaceComplete  bool
	MergedColumns      bool
	TargetOffset       int
	Location           Location
}

func collectQueryExpressionReview(statement *Statement, message protoreflect.Message, block int) {
	switch node := message.Interface().(type) {
	case *pgquery.SelectStmt:
		if node == nil || node.GetOp() != pgquery.SetOperation_SETOP_NONE {
			return
		}
		collectMixedJoinFact(statement, node, block)
		collectDuplicateOutputAliases(statement, node, block)
		emptyInputPossible := queryExpressionEmptyInputPossible(node)
		namespaceComplete, merged := queryExpressionNamespace(node.GetFromClause())
		statement.QueryExpressionFacts = append(statement.QueryExpressionFacts, QueryExpressionFact{
			Kind: QueryExpressionAggregateScope, QueryBlockID: block, EmptyInputPossible: emptyInputPossible,
			NamespaceComplete: namespaceComplete, MergedColumns: merged, Location: statement.Location,
		})
		for _, targetNode := range node.GetTargetList() {
			target := targetNode.GetResTarget()
			if target != nil {
				collectAggregateFacts(statement, target.GetVal(), block, "SELECT", false, emptyInputPossible)
			}
		}
		collectAggregateFacts(statement, node.GetHavingClause(), block, "HAVING", false, emptyInputPossible)
		for _, sortNode := range node.GetSortClause() {
			if sortBy := sortNode.GetSortBy(); sortBy != nil {
				collectAggregateFacts(statement, sortBy.GetNode(), block, "ORDER_BY", false, emptyInputPossible)
			}
		}
		collectPredicateExpressionFacts(statement, node.GetWhereClause(), "WHERE", block)
		collectPredicateExpressionFacts(statement, node.GetHavingClause(), "HAVING", block)
		for _, from := range node.GetFromClause() {
			collectJoinExpressionFacts(statement, from, block)
		}
	case *pgquery.UpdateStmt:
		collectPredicateExpressionFacts(statement, node.GetWhereClause(), "WHERE", block)
		for _, from := range node.GetFromClause() {
			collectJoinExpressionFacts(statement, from, block)
		}
	case *pgquery.DeleteStmt:
		collectPredicateExpressionFacts(statement, node.GetWhereClause(), "WHERE", block)
		for _, using := range node.GetUsingClause() {
			collectJoinExpressionFacts(statement, using, block)
		}
	case *pgquery.MergeStmt:
		collectPredicateExpressionFacts(statement, node.GetJoinCondition(), "JOIN_ON", block)
		collectJoinExpressionFacts(statement, node.GetSourceRelation(), block)
	}
}

func collectMixedJoinFact(statement *Statement, selectNode *pgquery.SelectStmt, block int) {
	if len(selectNode.GetFromClause()) < 2 {
		return
	}
	for _, source := range selectNode.GetFromClause() {
		join := source.GetJoinExpr()
		if join == nil {
			continue
		}
		position := joinRightLocation(join.GetRarg())
		statement.QueryExpressionFacts = append(statement.QueryExpressionFacts, QueryExpressionFact{
			Kind: QueryExpressionMixedJoin, QueryBlockID: block, Clause: "FROM",
			Location: sourceLocation(statement.SQL, position, boundedEnd(statement.SQL, position+1)),
		})
		return
	}
}

func collectDuplicateOutputAliases(statement *Statement, selectNode *pgquery.SelectStmt, block int) {
	seen := make(map[string]struct{})
	for _, targetNode := range selectNode.GetTargetList() {
		target := targetNode.GetResTarget()
		if target == nil || target.GetName() == "" {
			continue
		}
		name := target.GetName()
		if _, duplicate := seen[name]; !duplicate {
			seen[name] = struct{}{}
			continue
		}
		start := int(target.GetLocation())
		alias, location, ok := queryExpressionOutputAlias(statement.SQL, target)
		if !ok {
			continue
		}
		statement.QueryExpressionFacts = append(statement.QueryExpressionFacts, QueryExpressionFact{
			Kind: QueryExpressionDuplicateAlias, QueryBlockID: block, Clause: "SELECT",
			Alias: alias, Location: location, TargetOffset: start,
		})
	}
}

func collectPredicateExpressionFacts(statement *Statement, node *pgquery.Node, clause string, block int) {
	if node == nil {
		return
	}
	walkQueryExpressionNode(node.ProtoReflect(), func(message protoreflect.Message) {
		switch value := message.Interface().(type) {
		case *pgquery.BoolExpr:
			if fact, ok := scalarArrayORFact(statement.SQL, value, clause, block); ok {
				statement.QueryExpressionFacts = append(statement.QueryExpressionFacts, fact)
			}
		case *pgquery.A_Expr:
			if fact, ok := dateLiteralFact(statement.SQL, value, clause, block); ok {
				statement.QueryExpressionFacts = append(statement.QueryExpressionFacts, fact)
			}
		}
	})
}

func collectJoinExpressionFacts(statement *Statement, node *pgquery.Node, block int) {
	if node == nil {
		return
	}
	if join := node.GetJoinExpr(); join != nil {
		collectPredicateExpressionFacts(statement, join.GetQuals(), "JOIN_ON", block)
		collectJoinExpressionFacts(statement, join.GetLarg(), block)
		collectJoinExpressionFacts(statement, join.GetRarg(), block)
	}
}

func scalarArrayORFact(sql string, boolean *pgquery.BoolExpr, clause string, block int) (QueryExpressionFact, bool) {
	if boolean == nil || boolean.GetBoolop() != pgquery.BoolExprType_OR_EXPR || len(boolean.GetArgs()) < 2 {
		return QueryExpressionFact{}, false
	}
	first := boolean.GetArgs()[0].GetAExpr()
	operatorSchema, operator, operatorOK := queryExpressionOperatorIdentity(first)
	if !operatorOK || operator != "=" {
		return QueryExpressionFact{}, false
	}
	fact := QueryExpressionFact{Kind: QueryExpressionORScalarArray, QueryBlockID: block, Clause: clause, Operator: operator, OperatorSchema: operatorSchema}
	for _, arg := range boolean.GetArgs() {
		expression := arg.GetAExpr()
		if expression == nil || expression.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP {
			return QueryExpressionFact{}, false
		}
		branchSchema, branchOperator, ok := queryExpressionOperatorIdentity(expression)
		if !ok || branchOperator != operator || branchSchema != operatorSchema {
			return QueryExpressionFact{}, false
		}
		left, leftOK := convertColumnReference(sql, expression.GetLexpr().GetColumnRef())
		right, rightOK := convertColumnReference(sql, expression.GetRexpr().GetColumnRef())
		if leftOK == rightOK {
			return QueryExpressionFact{}, false
		}
		column, value := left, expression.GetRexpr()
		if rightOK {
			column, value = right, expression.GetLexpr()
		}
		column.QueryBlockID = block
		valueType, ok := scalarArrayValueType(value)
		if !ok || (fact.Column.Column.Value != "" && !sameColumnReference(fact.Column, column)) {
			return QueryExpressionFact{}, false
		}
		if fact.Column.Column.Value == "" {
			fact.Column = column
			fact.Location = column.Location
		}
		fact.OperandTypes = append(fact.OperandTypes, valueType)
	}
	return fact, true
}

func scalarArrayValueType(node *pgquery.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	if constant := node.GetAConst(); constant != nil && !constant.GetIsnull() {
		switch {
		case constant.GetIval() != nil:
			return "integer", true
		case constant.GetFval() != nil:
			return "numeric", true
		case constant.GetBoolval() != nil:
			return "boolean", true
		case constant.GetSval() != nil:
			return "unknown", true
		}
	}
	cast := node.GetTypeCast()
	if cast == nil || cast.GetArg().GetAConst() == nil {
		return "", false
	}
	typeName := builtinTypeName(cast.GetTypeName())
	if typeName == "" {
		return "", false
	}
	prefix := "cast:"
	if queryExpressionTypeSchema(cast.GetTypeName()) == "pg_catalog" {
		prefix = "cast:pg_catalog."
	}
	return prefix + typeName, true
}

func dateLiteralFact(sql string, expression *pgquery.A_Expr, clause string, block int) (QueryExpressionFact, bool) {
	operatorSchema, operator, ok := queryExpressionOperatorIdentity(expression)
	if !ok {
		return QueryExpressionFact{}, false
	}
	switch operator {
	case "=", "<>", "!=", "<", "<=", ">", ">=":
	default:
		return QueryExpressionFact{}, false
	}
	left, leftOK := convertColumnReference(sql, expression.GetLexpr().GetColumnRef())
	right, rightOK := convertColumnReference(sql, expression.GetRexpr().GetColumnRef())
	if leftOK == rightOK {
		return QueryExpressionFact{}, false
	}
	column, value := left, expression.GetRexpr()
	if rightOK {
		column, value = right, expression.GetLexpr()
	}
	constant := value.GetAConst()
	if constant == nil || constant.GetIsnull() || constant.GetSval() == nil {
		return QueryExpressionFact{}, false
	}
	column.QueryBlockID = block
	return QueryExpressionFact{Kind: QueryExpressionDateLiteral, QueryBlockID: block, Clause: clause, Column: column, Operator: operator, OperatorSchema: operatorSchema, OperandTypes: []string{"unknown"}, Location: column.Location}, true
}

func collectAggregateFacts(statement *Statement, node *pgquery.Node, block int, clause string, handled bool, emptyInputPossible bool) {
	if node == nil {
		return
	}
	collectAggregateMessage(statement, node.ProtoReflect(), block, clause, handled, emptyInputPossible)
}

func collectAggregateMessage(statement *Statement, message protoreflect.Message, block int, clause string, handled bool, emptyInputPossible bool) {
	if !message.IsValid() {
		return
	}
	if _, nested := message.Interface().(*pgquery.SelectStmt); nested {
		return
	}
	if coalesce, ok := message.Interface().(*pgquery.CoalesceExpr); ok && coalesceHasNonNullLiteral(coalesce) {
		handled = true
	}
	if function, ok := message.Interface().(*pgquery.FuncCall); ok {
		name, schema, valid := aggregateFunctionIdentity(function)
		if valid && (name == "count" || name == "sum") && !(name == "sum" && handled) &&
			len(function.GetArgs()) == 1 && !function.GetAggStar() &&
			function.GetOver() == nil && !function.GetFuncVariadic() {
			if column, direct := convertColumnReference(statement.SQL, function.GetArgs()[0].GetColumnRef()); direct {
				column.QueryBlockID = block
				kind := QueryExpressionCountColumn
				if name == "sum" {
					kind = QueryExpressionSumResult
				}
				start := int(function.GetLocation())
				_, end := sourceFunctionParts(statement.SQL, function)
				statement.QueryExpressionFacts = append(statement.QueryExpressionFacts, QueryExpressionFact{
					Kind: kind, QueryBlockID: block, Clause: clause, Column: column,
					FunctionSchema: schema, FunctionName: name, EmptyInputPossible: emptyInputPossible,
					AggregateFilter: function.GetAggFilter() != nil, AggregateOrder: len(function.GetAggOrder()) > 0,
					Location: sourceLocation(statement.SQL, start, end),
				})
			}
		}
	}
	if message.Descriptor() == nodeMessageDescriptor {
		oneofs := message.Descriptor().Oneofs()
		if oneofs.Len() == 1 {
			if field := message.WhichOneof(oneofs.Get(0)); field != nil && field.Kind() == protoreflect.MessageKind {
				collectAggregateMessage(statement, message.Get(field).Message(), block, clause, handled, emptyInputPossible)
			}
		}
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
				collectAggregateMessage(statement, value.List().Get(j).Message(), block, clause, handled, emptyInputPossible)
			}
		} else {
			collectAggregateMessage(statement, value.Message(), block, clause, handled, emptyInputPossible)
		}
	}
}

func queryExpressionNamespace(sources []*pgquery.Node) (bool, bool) {
	complete, merged := true, false
	for _, source := range sources {
		if relation := source.GetRangeVar(); relation != nil {
			complete = complete && relation.GetCatalogname() == "" && len(relation.GetAlias().GetColnames()) == 0
			continue
		}
		if join := source.GetJoinExpr(); join != nil && join.GetAlias() == nil {
			childComplete, childMerged := queryExpressionNamespace([]*pgquery.Node{join.GetLarg(), join.GetRarg()})
			complete = complete && childComplete
			merged = merged || childMerged || join.GetIsNatural() || len(join.GetUsingClause()) > 0
			continue
		}
		complete = false
	}
	return complete, merged
}

func queryExpressionEmptyInputPossible(node *pgquery.SelectStmt) bool {
	if node == nil || len(node.GetGroupClause()) == 0 {
		return true
	}
	for _, item := range node.GetGroupClause() {
		if queryExpressionGroupingSetMayBeEmpty(item.GetGroupingSet()) {
			return true
		}
	}
	return false
}

func queryExpressionGroupingSetMayBeEmpty(set *pgquery.GroupingSet) bool {
	if set == nil {
		return false
	}
	switch set.GetKind() {
	case pgquery.GroupingSetKind_GROUPING_SET_EMPTY,
		pgquery.GroupingSetKind_GROUPING_SET_ROLLUP,
		pgquery.GroupingSetKind_GROUPING_SET_CUBE:
		return true
	case pgquery.GroupingSetKind_GROUPING_SET_SETS:
		for _, content := range set.GetContent() {
			if queryExpressionGroupingSetMayBeEmpty(content.GetGroupingSet()) {
				return true
			}
		}
	}
	return false
}

func coalesceHasNonNullLiteral(expression *pgquery.CoalesceExpr) bool {
	if expression == nil {
		return false
	}
	for _, argument := range expression.GetArgs() {
		if queryExpressionNonNullConstant(argument) {
			return true
		}
	}
	return false
}

func queryExpressionNonNullConstant(node *pgquery.Node) bool {
	if node == nil {
		return false
	}
	if cast := node.GetTypeCast(); cast != nil {
		return builtinTypeName(cast.GetTypeName()) != "" && queryExpressionNonNullConstant(cast.GetArg())
	}
	constant := node.GetAConst()
	return constant != nil && !constant.GetIsnull()
}

func queryExpressionOperatorIdentity(expression *pgquery.A_Expr) (schema, operator string, ok bool) {
	if expression == nil || expression.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP {
		return "", "", false
	}
	names := expression.GetName()
	if len(names) == 1 && names[0].GetString_() != nil {
		return "", names[0].GetString_().GetSval(), true
	}
	if len(names) == 2 && names[0].GetString_() != nil && names[1].GetString_() != nil && names[0].GetString_().GetSval() == "pg_catalog" {
		return "pg_catalog", names[1].GetString_().GetSval(), true
	}
	return "", "", false
}

func aggregateFunctionIdentity(function *pgquery.FuncCall) (name, schema string, ok bool) {
	if function == nil || len(function.GetFuncname()) == 0 || len(function.GetFuncname()) > 2 {
		return "", "", false
	}
	parts := make([]string, 0, len(function.GetFuncname()))
	for _, node := range function.GetFuncname() {
		value := node.GetString_()
		if value == nil {
			return "", "", false
		}
		parts = append(parts, value.GetSval())
	}
	name = parts[len(parts)-1]
	if len(parts) == 2 {
		schema = parts[0]
	}
	return name, schema, true
}

func queryExpressionTypeSchema(name *pgquery.TypeName) string {
	if name == nil || len(name.GetNames()) != 2 || name.GetNames()[0].GetString_() == nil {
		return ""
	}
	return name.GetNames()[0].GetString_().GetSval()
}

func builtinTypeName(name *pgquery.TypeName) string {
	if name == nil || len(name.GetNames()) == 0 || len(name.GetArrayBounds()) != 0 {
		return ""
	}
	parts := make([]string, 0, len(name.GetNames()))
	for _, node := range name.GetNames() {
		if value := node.GetString_(); value != nil {
			parts = append(parts, value.GetSval())
		}
	}
	if len(parts) == 2 && parts[0] == "pg_catalog" {
		parts = parts[1:]
	}
	if len(parts) != 1 {
		return ""
	}
	value := strings.ToLower(parts[0])
	switch value {
	case "bool", "boolean", "int2", "smallint", "int4", "integer", "int8", "bigint", "numeric", "decimal", "float4", "real", "float8", "double precision", "text", "varchar", "character varying", "bpchar", "character", "date", "timestamp", "timestamptz", "uuid":
		return value
	}
	return ""
}

func walkQueryExpressionNode(message protoreflect.Message, visit func(protoreflect.Message)) {
	if !message.IsValid() {
		return
	}
	switch message.Interface().(type) {
	case *pgquery.SelectStmt, *pgquery.InsertStmt, *pgquery.UpdateStmt, *pgquery.DeleteStmt, *pgquery.MergeStmt:
		return
	}
	visit(message)
	fields := message.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if !message.Has(field) || field.Kind() != protoreflect.MessageKind {
			continue
		}
		value := message.Get(field)
		if field.IsList() {
			for j := 0; j < value.List().Len(); j++ {
				walkQueryExpressionNode(value.List().Get(j).Message(), visit)
			}
		} else {
			walkQueryExpressionNode(value.Message(), visit)
		}
	}
}

// queryExpressionOutputAlias locates the final target token using PostgreSQL's
// scanner; strings, comments and nested expressions cannot masquerade as aliases.
func queryExpressionOutputAlias(sql string, target *pgquery.ResTarget) (Identifier, Location, bool) {
	scan, err := pgquery.Scan(sql)
	if err != nil || target == nil {
		return Identifier{}, Location{}, false
	}
	depth := 0
	var alias Identifier
	var location Location
	for _, token := range scan.GetTokens() {
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < int(target.GetLocation()) || start < 0 || end > len(sql) {
			continue
		}
		text := sql[start:end]
		if token.GetToken() == pgquery.Token_C_COMMENT || token.GetToken() == pgquery.Token_SQL_COMMENT {
			continue
		}
		if depth == 0 {
			switch strings.ToUpper(text) {
			case ",", ")", ";", "FROM", "WHERE", "GROUP", "HAVING", "WINDOW", "ORDER", "LIMIT", "OFFSET", "FETCH", "FOR", "UNION", "INTERSECT", "EXCEPT", "INTO":
				return alias, location, alias.Value == target.GetName() && location.EndOffset > location.StartOffset
			}
		}
		switch text {
		case "(", "[":
			depth++
		case ")", "]":
			depth--
		}
		if depth == 0 {
			identifier, identifierEnd := scanIdentifier(sql, start)
			if identifierEnd == end {
				alias = identifier
				location = sourceLocation(sql, start, end)
			}
		}
	}
	return alias, location, alias.Value == target.GetName() && location.EndOffset > location.StartOffset
}

// Later set-operation branches do not contribute result labels. Nested SELECTs
// within those branches retain their own output contracts and are not discarded.
func finishQueryExpressionReview(statement *Statement, root *pgquery.Node) {
	hasDuplicate := false
	for _, fact := range statement.QueryExpressionFacts {
		hasDuplicate = hasDuplicate || fact.Kind == QueryExpressionDuplicateAlias
	}
	if !hasDuplicate {
		return
	}
	ignored := make(map[int]bool)
	var discardTargets func(*pgquery.SelectStmt)
	discardTargets = func(node *pgquery.SelectStmt) {
		if node == nil {
			return
		}
		for _, target := range node.GetTargetList() {
			if result := target.GetResTarget(); result != nil {
				ignored[int(result.GetLocation())] = true
			}
		}
		discardTargets(node.GetLarg())
		discardTargets(node.GetRarg())
	}
	walkNode(root, func(message protoreflect.Message) {
		if node, ok := message.Interface().(*pgquery.SelectStmt); ok && node.GetOp() != pgquery.SetOperation_SETOP_NONE {
			discardTargets(node.GetRarg())
		}
	})
	kept := statement.QueryExpressionFacts[:0]
	for _, fact := range statement.QueryExpressionFacts {
		if fact.Kind == QueryExpressionDuplicateAlias && ignored[fact.TargetOffset] {
			continue
		}
		kept = append(kept, fact)
	}
	statement.QueryExpressionFacts = kept
}
