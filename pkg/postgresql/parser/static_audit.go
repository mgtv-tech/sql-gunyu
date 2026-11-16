package parser

import (
	"sort"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// StaticAuditFact is source evidence for an advisory that needs no catalog or plan.
// Kind names identify syntax facts, not a database execution strategy.
type StaticAuditFact struct {
	Kind         string
	QueryBlockID int
	Clause       string
	Column       ColumnReference
	Operator     string
	Location     Location
}

// FunctionCall retains a PostgreSQL-normalized function name and its source.
// Parts preserves identifier boundaries, including quoted names containing dots.
type FunctionCall struct {
	Name         string
	Parts        []Identifier
	QueryBlockID int
	Location     Location
}

// CanonicalName returns a normalized name with unambiguous SQL identifier
// boundaries. Unlike Name, it distinguishes a.b from the single name "a.b".
func (call FunctionCall) CanonicalName() string {
	parts := make([]string, 0, len(call.Parts))
	for _, part := range call.Parts {
		parts = append(parts, canonicalIdentifier(part.Value))
	}
	return strings.Join(parts, ".")
}

func canonicalIdentifier(value string) string {
	plain := value != ""
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !(c >= 'a' && c <= 'z' || c == '_' || i > 0 && (c >= '0' && c <= '9' || c == '$')) {
			plain = false
			break
		}
	}
	if plain {
		return value
	}
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func collectStaticAudit(statement *Statement, message protoreflect.Message, block int) {
	sql := statement.SQL
	if function, ok := message.Interface().(*pgquery.FuncCall); ok {
		position := int(function.GetLocation())
		// Parser-generated calls (for example LIKE ESCAPE) have no source name.
		if position >= 0 {
			parts, end := sourceFunctionParts(sql, function)
			if len(parts) == len(function.GetFuncname()) {
				for i, part := range function.GetFuncname() {
					applyIdentifierValue(&parts[i], part.GetString_().GetSval())
				}
				statement.FunctionCalls = append(statement.FunctionCalls, FunctionCall{Name: functionName(function), Parts: parts, QueryBlockID: block, Location: sourceLocation(sql, position, end)})
			}
		}
	}
	switch node := message.Interface().(type) {
	case *pgquery.SelectStmt:
		collectSelectAudit(statement, node, block)
	case *pgquery.UpdateStmt:
		collectDMLWhereAudit(statement, node.GetWhereClause(), node.GetFromClause(), block)
	case *pgquery.DeleteStmt:
		collectDMLWhereAudit(statement, node.GetWhereClause(), node.GetUsingClause(), block)
	case *pgquery.WithClause:
		if node.GetRecursive() {
			collectRecursiveAudit(statement, node, block)
		}
	}
	// Collect all source literals once per statement block, without entering a
	// nested SELECT. Field names provide clause ownership even for expressions
	// that are deliberately absent from the access-path skeleton.
	switch message.Interface().(type) {
	case *pgquery.SelectStmt, *pgquery.InsertStmt, *pgquery.UpdateStmt, *pgquery.DeleteStmt, *pgquery.MergeStmt:
		collectAuditLiterals(statement, message, block, "STATEMENT", true)
	}
}

func collectInsertAudit(statement *Statement, node *pgquery.InsertStmt) {
	switch node.GetOverride() {
	case pgquery.OverridingKind_OVERRIDING_USER_VALUE:
		statement.InsertOverride = "USER"
	case pgquery.OverridingKind_OVERRIDING_SYSTEM_VALUE:
		statement.InsertOverride = "SYSTEM"
	}
	for _, target := range node.GetCols() {
		column := target.GetResTarget()
		identifier, _ := scanIdentifier(statement.SQL, int(column.GetLocation()))
		applyIdentifierValue(&identifier, column.GetName())
		statement.InsertTargetColumns = append(statement.InsertTargetColumns, identifier)
	}
	for _, values := range node.GetSelectStmt().GetSelectStmt().GetValuesLists() {
		row := make([]bool, 0, len(values.GetList().GetItems()))
		for _, value := range values.GetList().GetItems() {
			row = append(row, value.GetSetToDefault() != nil)
		}
		statement.InsertValueDefaults = append(statement.InsertValueDefaults, row)
	}
	if conflict := node.GetOnConflictClause(); conflict != nil {
		collectAssignments(statement, conflict.GetTargetList(), "ON_CONFLICT")
	}
}

func collectAssignments(statement *Statement, targets []*pgquery.Node, clause string) {
	for _, target := range targets {
		result := target.GetResTarget()
		if result == nil || result.GetName() == "" {
			continue
		}
		identifier, end := scanIdentifier(statement.SQL, int(result.GetLocation()))
		applyIdentifierValue(&identifier, result.GetName())
		value := result.GetVal()
		if assignment := value.GetMultiAssignRef(); assignment != nil {
			items := assignment.GetSource().GetRowExpr().GetArgs()
			position := int(assignment.GetColno()) - 1
			if position >= 0 && position < len(items) {
				value = items[position]
			}
		}
		statement.UpdateAssignments = append(statement.UpdateAssignments, ColumnAssignment{
			Column: identifier, Default: value.GetSetToDefault() != nil,
			Clause: clause, Location: sourceLocation(statement.SQL, int(result.GetLocation()), end),
		})
	}
}

func sourceFunctionParts(sql string, function *pgquery.FuncCall) ([]Identifier, int) {
	position := int(function.GetLocation())
	var parts []Identifier
	for i, name := range function.GetFuncname() {
		if i > 0 {
			position = skipDot(sql, position)
		}
		part, end := scanIdentifier(sql, position)
		if part.Value != name.GetString_().GetSval() {
			// SQL-syntax calls can have an implicit pg_catalog qualifier, and
			// comments may separate name components. Keep the parser's canonical
			// identity even when the simple source-name scanner cannot match it.
			parts = make([]Identifier, 0, len(function.GetFuncname()))
			for _, component := range function.GetFuncname() {
				parts = append(parts, Identifier{Value: component.GetString_().GetSval()})
			}
			_, end = scanIdentifier(sql, int(function.GetLocation()))
			return parts, end
		}
		parts = append(parts, part)
		position = end
	}
	return parts, position
}

func collectDMLWhereAudit(statement *Statement, where *pgquery.Node, sources []*pgquery.Node, block int) {
	count, merged := 1, false
	for _, source := range sources {
		n, hasMerged := auditRelationCount(source)
		count += n
		merged = merged || hasMerged
		collectJoinAudit(statement, source, block)
	}
	if count > 1 && !merged {
		collectUnqualifiedAudit(statement, where, "WHERE", block)
	}
	collectNegativeAudit(statement, where, "WHERE", block, false)
}

func collectAuditLiterals(statement *Statement, message protoreflect.Message, block int, clause string, root bool) {
	if !message.IsValid() {
		return
	}
	if !root {
		switch message.Interface().(type) {
		case *pgquery.SelectStmt, *pgquery.InsertStmt, *pgquery.UpdateStmt, *pgquery.DeleteStmt, *pgquery.MergeStmt:
			return
		}
	}
	if constant, ok := message.Interface().(*pgquery.A_Const); ok && constant.GetSval() != nil && constant.GetLocation() >= 0 {
		text := constant.GetSval().GetSval()
		if strings.TrimSpace(text) != text {
			start := int(constant.GetLocation())
			statement.Conditions = append(statement.Conditions, Condition{Kind: ConditionStringPadding, QueryBlockID: block, Clause: clause, Pattern: text, Location: sourceLocation(statement.SQL, start, boundedEnd(statement.SQL, start+1))})
		}
	}
	fields := message.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if !message.Has(field) || field.Kind() != protoreflect.MessageKind {
			continue
		}
		childClause := clause
		switch field.Name() {
		case "where_clause":
			childClause = "WHERE"
		case "having_clause":
			childClause = "HAVING"
		case "quals":
			childClause = "JOIN_ON"
		case "target_list":
			childClause = "SELECT"
			if _, update := message.Interface().(*pgquery.UpdateStmt); update {
				childClause = "SET"
			}
			if _, conflict := message.Interface().(*pgquery.OnConflictClause); conflict {
				childClause = "SET"
			}
		case "returning_list":
			childClause = "RETURNING"
		case "values_lists":
			childClause = "VALUES"
		case "sort_clause":
			childClause = "ORDER_BY"
		case "group_clause":
			childClause = "GROUP_BY"
		case "limit_count", "limit_offset":
			childClause = "LIMIT"
		case "window_clause":
			childClause = "WINDOW"
		}
		value := message.Get(field)
		if field.IsList() {
			for j := 0; j < value.List().Len(); j++ {
				collectAuditLiterals(statement, value.List().Get(j).Message(), block, childClause, false)
			}
		} else {
			collectAuditLiterals(statement, value.Message(), block, childClause, false)
		}
	}
}

func appendAudit(statement *Statement, kind, clause string, block int, location Location, column ColumnReference, operator string) {
	statement.StaticAuditFacts = append(statement.StaticAuditFacts, StaticAuditFact{Kind: kind, Clause: clause, QueryBlockID: block, Location: location, Column: column, Operator: operator})
}

func collectSelectAudit(statement *Statement, node *pgquery.SelectStmt, block int) {
	sql := statement.SQL
	if len(node.GetGroupClause()) > 0 && len(node.GetSortClause()) == 0 {
		term := convertClauseTerm(sql, node.GetGroupClause()[0], "GROUP_BY", block)
		appendAudit(statement, "GROUP_BY_WITHOUT_ORDER", "GROUP_BY", block, term.Location, ColumnReference{}, "")
	}
	count, merged := 0, false
	for _, from := range node.GetFromClause() {
		n, hasMerged := auditRelationCount(from)
		count += n
		merged = merged || hasMerged
	}
	if count > 1 && !merged {
		collectUnqualifiedAudit(statement, node.GetWhereClause(), "WHERE", block)
		for _, target := range node.GetTargetList() {
			collectUnqualifiedAudit(statement, target.GetResTarget().GetVal(), "SELECT", block)
		}
	}
	for _, target := range node.GetTargetList() {
		value := target.GetResTarget().GetVal()
		if value == nil {
			continue
		}
		walkConditionMessage(value.ProtoReflect(), false, func(message protoreflect.Message, _ bool) {
			if link, ok := message.Interface().(*pgquery.SubLink); ok && link.GetSubLinkType() == pgquery.SubLinkType_EXPR_SUBLINK {
				start := int(link.GetLocation())
				appendAudit(statement, "SCALAR_SUBQUERY_PROJECTION", "SELECT", block, sourceLocation(sql, start, boundedEnd(sql, start+1)), ColumnReference{}, "")
			}
		})
	}
	collectNegativeAudit(statement, node.GetWhereClause(), "WHERE", block, false)
	collectNegativeAudit(statement, node.GetHavingClause(), "HAVING", block, false)
	for _, from := range node.GetFromClause() {
		collectJoinAudit(statement, from, block)
	}
	// Only plain comma-separated relations with no WHERE or HAVING prove an
	// unconditional product. Aggregate names do not establish join conditions.
	if len(node.GetFromClause()) > 1 && node.GetWhereClause() == nil && node.GetHavingClause() == nil {
		plain := true
		for _, from := range node.GetFromClause() {
			plain = plain && from.GetRangeVar() != nil
		}
		if plain {
			relation := convertRangeVar(sql, node.GetFromClause()[1].GetRangeVar())
			appendAudit(statement, "IMPLICIT_CROSS_JOIN", "FROM", block, relation.Location, ColumnReference{}, "")
		}
	}
	collectSemiJoinAudit(statement, node.GetWhereClause(), node, block)
}

func auditRelationCount(node *pgquery.Node) (int, bool) {
	if node == nil {
		return 0, false
	}
	if join := node.GetJoinExpr(); join != nil {
		left, lm := auditRelationCount(join.GetLarg())
		right, rm := auditRelationCount(join.GetRarg())
		// A join alias is a single externally visible namespace.
		if join.GetAlias() != nil {
			return 1, true
		}
		return left + right, lm || rm || join.GetIsNatural() || len(join.GetUsingClause()) > 0
	}
	if node.GetRangeVar() != nil || node.GetRangeSubselect() != nil || node.GetRangeFunction() != nil || node.GetRangeTableSample() != nil {
		return 1, false
	}
	return 0, false
}

func collectUnqualifiedAudit(statement *Statement, node *pgquery.Node, clause string, block int) {
	if node == nil {
		return
	}
	walkConditionMessage(node.ProtoReflect(), false, func(message protoreflect.Message, _ bool) {
		column, ok := message.Interface().(*pgquery.ColumnRef)
		if !ok {
			return
		}
		reference, ok := convertColumnReference(statement.SQL, column)
		if !ok || reference.Relation.Value != "" {
			return
		}
		reference.QueryBlockID = block
		kind := "UNQUALIFIED_WHERE_COLUMN"
		if clause == "SELECT" {
			kind = "UNQUALIFIED_PROJECTION_COLUMN"
		}
		appendAudit(statement, kind, clause, block, reference.Location, reference, "")
	})
}

func collectJoinAudit(statement *Statement, node *pgquery.Node, block int) {
	if node == nil || node.GetJoinExpr() == nil {
		return
	}
	join := node.GetJoinExpr()
	collectNegativeAudit(statement, join.GetQuals(), "JOIN_ON", block, false)
	collectJoinAudit(statement, join.GetLarg(), block)
	collectJoinAudit(statement, join.GetRarg(), block)
}

func collectNegativeAudit(statement *Statement, node *pgquery.Node, clause string, block int, negated bool) {
	if node == nil {
		return
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if boolean.GetBoolop() == pgquery.BoolExprType_NOT_EXPR {
			negated = !negated
		}
		for _, arg := range boolean.GetArgs() {
			collectNegativeAudit(statement, arg, clause, block, negated)
		}
		return
	}
	var column ColumnReference
	var operator string
	var ok bool
	if expression := node.GetAExpr(); expression != nil {
		column, ok = convertColumnReference(statement.SQL, expression.GetLexpr().GetColumnRef())
		intrinsic := false
		switch expression.GetKind() {
		case pgquery.A_Expr_Kind_AEXPR_LIKE, pgquery.A_Expr_Kind_AEXPR_ILIKE:
			operator = "NOT LIKE"
			if expression.GetKind() == pgquery.A_Expr_Kind_AEXPR_ILIKE {
				operator = "NOT ILIKE"
			}
			intrinsic = strings.HasPrefix(expressionOperator(expression), "!")
		case pgquery.A_Expr_Kind_AEXPR_IN:
			operator = "NOT IN"
			intrinsic = expressionOperator(expression) == "<>"
		case pgquery.A_Expr_Kind_AEXPR_BETWEEN, pgquery.A_Expr_Kind_AEXPR_BETWEEN_SYM:
			operator = "NOT BETWEEN"
		case pgquery.A_Expr_Kind_AEXPR_NOT_BETWEEN, pgquery.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM:
			operator = "NOT BETWEEN"
			intrinsic = true
		default:
			return
		}
		if intrinsic == negated {
			return
		}
	} else if link := node.GetSubLink(); link != nil {
		column, ok = convertColumnReference(statement.SQL, link.GetTestexpr().GetColumnRef())
		if !negated || link.GetSubLinkType() != pgquery.SubLinkType_ANY_SUBLINK || subLinkOperator(link) != "" {
			return
		}
		operator = "NOT IN"
	} else {
		return
	}
	if ok {
		column.QueryBlockID = block
		appendAudit(statement, "NEGATIVE_PREDICATE", clause, block, column.Location, column, operator)
	}
}

func collectRecursiveAudit(statement *Statement, with *pgquery.WithClause, block int) {
	for _, item := range with.GetCtes() {
		cte := item.GetCommonTableExpr()
		if cte == nil || cte.GetCycleClause() != nil {
			continue
		}
		query := cte.GetCtequery().GetSelectStmt()
		if query == nil || query.GetOp() != pgquery.SetOperation_SETOP_UNION || query.GetWithClause() != nil {
			continue
		}
		recursive := query.GetRarg()
		if recursive == nil || recursive.GetWithClause() != nil || recursive.GetOp() != pgquery.SetOperation_SETOP_NONE {
			continue
		}
		aliases := map[string]bool{}
		relationCount := 0
		for _, from := range recursive.GetFromClause() {
			recursiveRelationAliases(from, cte.GetCtename(), aliases)
			n, _ := auditRelationCount(from)
			relationCount += n
		}
		steps := recursiveStepDirections(cte, query.GetLarg(), recursive, aliases, relationCount == 1)
		if len(aliases) == 0 || recognizableRecursiveGuard(recursive.GetWhereClause(), aliases, relationCount == 1, steps) {
			continue
		}
		start := int(cte.GetLocation())
		_, end := scanIdentifier(statement.SQL, start)
		appendAudit(statement, "RECURSIVE_CTE_WITHOUT_GUARD", "WITH", block, sourceLocation(statement.SQL, start, end), ColumnReference{}, "")
	}
}

func recursiveRelationAliases(node *pgquery.Node, name string, aliases map[string]bool) {
	if node == nil {
		return
	}
	if relation := node.GetRangeVar(); relation != nil && relation.GetSchemaname() == "" && relation.GetRelname() == name {
		alias := name
		if relation.GetAlias() != nil {
			alias = relation.GetAlias().GetAliasname()
		}
		aliases[alias] = true
	}
	if join := node.GetJoinExpr(); join != nil {
		recursiveRelationAliases(join.GetLarg(), name, aliases)
		recursiveRelationAliases(join.GetRarg(), name, aliases)
	}
}

func recognizableRecursiveGuard(node *pgquery.Node, aliases map[string]bool, unqualified bool, steps map[string]int) bool {
	if node == nil {
		return false
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if boolean.GetBoolop() != pgquery.BoolExprType_AND_EXPR {
			return false
		}
		for _, arg := range boolean.GetArgs() {
			if recognizableRecursiveGuard(arg, aliases, unqualified, steps) {
				return true
			}
		}
		return false
	}
	expression := node.GetAExpr()
	if expression == nil || expression.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP {
		return false
	}
	operator := expressionOperator(expression)
	switch operator {
	case "<", "<=", ">", ">=":
	default:
		return false
	}
	column, value := expression.GetLexpr().GetColumnRef(), expression.GetRexpr()
	reversed := column == nil
	if reversed {
		column, value = expression.GetRexpr().GetColumnRef(), expression.GetLexpr()
	}
	if _, ok := integerNodeValue(value); !ok {
		return false
	}
	upperBound := operator == "<" || operator == "<="
	if reversed {
		upperBound = !upperBound
	}
	requiredDirection := -1
	if upperBound {
		requiredDirection = 1
	}
	name := recursiveColumnName(column, aliases, unqualified)
	return name != "" && steps[name] == requiredDirection
}

// The candidate is limited to a positive top-level IN conjunct over a single
// plain relation and direct column, with no expressions whose volatility,
// aggregation, NULL handling, or row-count semantics would need metadata.
func collectSemiJoinAudit(statement *Statement, node *pgquery.Node, outer *pgquery.SelectStmt, block int) {
	if node == nil || len(outer.GetLockingClause()) != 0 {
		return
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if boolean.GetBoolop() == pgquery.BoolExprType_AND_EXPR {
			for _, arg := range boolean.GetArgs() {
				collectSemiJoinAudit(statement, arg, outer, block)
			}
		}
		return
	}
	link := node.GetSubLink()
	if link == nil || link.GetSubLinkType() != pgquery.SubLinkType_ANY_SUBLINK || subLinkOperator(link) != "" {
		return
	}
	left, ok := convertColumnReference(statement.SQL, link.GetTestexpr().GetColumnRef())
	if !ok {
		return
	}
	inner := link.GetSubselect().GetSelectStmt()
	if inner == nil || inner.GetOp() != pgquery.SetOperation_SETOP_NONE || inner.GetWithClause() != nil || len(inner.GetFromClause()) != 1 || inner.GetFromClause()[0].GetRangeVar() == nil || len(inner.GetTargetList()) != 1 || !simpleSemiJoinReviewFilter(inner.GetWhereClause()) || inner.GetHavingClause() != nil || len(inner.GetGroupClause()) != 0 || len(inner.GetDistinctClause()) != 0 || len(inner.GetWindowClause()) != 0 || len(inner.GetSortClause()) != 0 || inner.GetLimitCount() != nil || inner.GetLimitOffset() != nil || len(inner.GetLockingClause()) != 0 {
		return
	}
	projection, ok := convertColumnReference(statement.SQL, inner.GetTargetList()[0].GetResTarget().GetVal().GetColumnRef())
	if !ok {
		return
	}
	relation := inner.GetFromClause()[0].GetRangeVar()
	qualifier := relation.GetRelname()
	if relation.GetAlias() != nil {
		qualifier = relation.GetAlias().GetAliasname()
	}
	// An unqualified output remains unresolved and can be correlated. This
	// source-only review never asserts local ownership or supplies a rewrite.
	// Explicit qualification to another scope remains outside this subset.
	if (projection.Relation.Value != "" && projection.Relation.Value != qualifier) || projection.Schema.Value != "" {
		return
	}
	left.QueryBlockID = block
	appendAudit(statement, "SUBQUERY_TO_JOIN_CANDIDATE", "WHERE", block, left.Location, left, "IN")
}

// Restrict advisory expansion to ordinary comparisons of direct columns and
// constants. Volatility, subqueries, casts and compound expressions need their
// own proof; a nullable literal is retained without assuming two-valued logic.
func simpleSemiJoinReviewFilter(node *pgquery.Node) bool {
	if node == nil {
		return true
	}
	if boolean := node.GetBoolExpr(); boolean != nil {
		if boolean.GetBoolop() != pgquery.BoolExprType_AND_EXPR {
			return false
		}
		for _, argument := range boolean.GetArgs() {
			if !simpleSemiJoinReviewFilter(argument) {
				return false
			}
		}
		return true
	}
	expression := node.GetAExpr()
	if expression == nil || expression.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP || len(expression.GetName()) != 1 {
		return false
	}
	switch expressionOperator(expression) {
	case "=", "<>", "!=", "<", "<=", ">", ">=":
	default:
		return false
	}
	simple := func(value *pgquery.Node) bool {
		return value.GetAConst() != nil || value.GetColumnRef() != nil && !columnHasStar(value.GetColumnRef())
	}
	return simple(expression.GetLexpr()) && simple(expression.GetRexpr())
}

func finishStaticAudit(statement *Statement) {
	// Existing comparison evidence carries column ownership; merge it into the
	// general literal fact at the same location instead of producing duplicates.
	padding := map[int]int{}
	conditions := make([]Condition, 0, len(statement.Conditions))
	for _, condition := range statement.Conditions {
		if condition.Kind == ConditionStringPadding {
			start := condition.Location.StartOffset
			if index, exists := padding[start]; exists {
				if condition.Column.Column.Value != "" {
					conditions[index] = condition
				}
				continue
			}
			padding[start] = len(conditions)
		}
		conditions = append(conditions, condition)
	}
	statement.Conditions = conditions
	if len(padding) > 0 {
		// Use PostgreSQL's scanner for quoted, escape and dollar-quoted literals.
		if scan, err := pgquery.Scan(statement.SQL); err == nil {
			for _, token := range scan.GetTokens() {
				if index, found := padding[int(token.GetStart())]; found {
					statement.Conditions[index].Location.EndOffset = int(token.GetEnd())
				}
			}
		}
	}
	sort.SliceStable(statement.StaticAuditFacts, func(i, j int) bool {
		return statement.StaticAuditFacts[i].Location.StartOffset < statement.StaticAuditFacts[j].Location.StartOffset
	})
	sort.SliceStable(statement.FunctionCalls, func(i, j int) bool {
		return statement.FunctionCalls[i].Location.StartOffset < statement.FunctionCalls[j].Location.StartOffset
	})
}
