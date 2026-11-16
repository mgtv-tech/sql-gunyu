package parser

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var nodeMessageDescriptor = (&pgquery.Node{}).ProtoReflect().Descriptor()

func convertStatement(sql string, raw *pgquery.RawStmt) (*Statement, error) {
	root := raw.GetStmt()
	statement := &Statement{
		SQL:      sql,
		Location: sourceLocation(sql, int(raw.GetStmtLocation()), statementEnd(sql, raw)),
	}

	switch {
	case root.GetSelectStmt() != nil:
		statement.Kind = StatementSelect
		statement.WherePresent = root.GetSelectStmt().GetWhereClause() != nil
	case root.GetInsertStmt() != nil:
		statement.Kind = StatementInsert
	case root.GetUpdateStmt() != nil:
		statement.Kind = StatementUpdate
		statement.WherePresent = root.GetUpdateStmt().GetWhereClause() != nil
	case root.GetDeleteStmt() != nil:
		statement.Kind = StatementDelete
		statement.WherePresent = root.GetDeleteStmt().GetWhereClause() != nil
	case root.GetMergeStmt() != nil:
		statement.Kind = StatementMerge
	default:
		return nil, &UnsupportedStatementError{NodeType: rootNodeType(root)}
	}

	features := make(map[Feature]struct{})
	nodeTypes := make(map[string]struct{})
	cteBodies := make(map[any]int)
	cteOrdinals := make(map[*pgquery.CommonTableExpr]int)
	recursiveCTEs := make(map[*pgquery.CommonTableExpr]bool)
	writeTargets := make(map[*pgquery.RangeVar]bool)
	selectBlocks := make(map[*pgquery.SelectStmt]int)
	provenanceCTEs := make(map[int]*pgquery.CommonTableExpr)
	subLinks := make(map[subLinkKey]*pgquery.SubLink)
	statement.QueryBlocks = walkNodeByQueryBlock(root, func(message protoreflect.Message, queryBlockID int) {
		nodeTypes[string(message.Descriptor().FullName())] = struct{}{}
		if index, exists := cteBodies[message.Interface()]; exists {
			statement.CTEDefinitions[index].DefinitionQueryBlockID = queryBlockID
		}
		if target := nativeWriteTarget(message.Interface()); target != nil {
			writeTargets[target] = true
		}
		collectStaticAudit(statement, message, queryBlockID)
		collectQueryExpressionReview(statement, message, queryBlockID)
		collectQueryJoinReview(statement, message, queryBlockID)
		collectQueryGroupingReview(statement, message, queryBlockID)
		collectQueryDMLReview(statement, message, queryBlockID)
		switch node := message.Interface().(type) {
		case *pgquery.RangeVar:
			relation := convertRangeVar(sql, node)
			relation.QueryBlockID = queryBlockID
			relation.WriteTarget = writeTargets[node]
			statement.Relations = append(statement.Relations, relation)
		case *pgquery.RangeSubselect:
			features[FeatureSubquery] = struct{}{}
			if node.GetLateral() {
				features[FeatureLateral] = struct{}{}
			}
		case *pgquery.RangeFunction:
			if node.GetLateral() {
				features[FeatureLateral] = struct{}{}
			}
		case *pgquery.SubLink:
			features[FeatureSubquery] = struct{}{}
			subLinks[subLinkKey{queryBlockID, int(node.GetLocation())}] = node
		case *pgquery.JoinExpr:
			statement.JoinClauses = append(statement.JoinClauses, convertJoinClause(sql, node, queryBlockID))
			collectPredicateClause(statement, node.GetQuals(), "JOIN_ON", queryBlockID)
		case *pgquery.WithClause:
			for ordinal, item := range node.GetCtes() {
				if cte := item.GetCommonTableExpr(); cte != nil {
					cteOrdinals[cte] = ordinal
					recursiveCTEs[cte] = node.GetRecursive()
				}
			}
		case *pgquery.CommonTableExpr:
			provenanceCTEs[len(statement.CTEDefinitions)] = node
			features[FeatureCTE] = struct{}{}
			features[FeatureSubquery] = struct{}{}
			identifier, identifierEnd := scanIdentifier(sql, int(node.GetLocation()))
			applyIdentifierValue(&identifier, node.GetCtename())
			statement.CTEs = append(statement.CTEs, identifier)
			definition := CTEDefinition{
				Name: identifier, QueryBlockID: queryBlockID, DefinitionQueryBlockID: -1,
				Materialization: "DEFAULT", WithOrdinal: cteOrdinals[node], WithRecursive: recursiveCTEs[node],
				Location: sourceLocation(sql, int(node.GetLocation()), identifierEnd),
			}
			switch node.GetCtematerialized() {
			case pgquery.CTEMaterialize_CTEMaterializeAlways:
				definition.Materialization = "MATERIALIZED"
			case pgquery.CTEMaterialize_CTEMaterializeNever:
				definition.Materialization = "NOT MATERIALIZED"
			}
			if body := nativeStatement(node.GetCtequery()); body != nil {
				cteBodies[body] = len(statement.CTEDefinitions)
				definition.Kind = nativeStatementKind(body)
			}
			statement.CTEDefinitions = append(statement.CTEDefinitions, definition)
		case *pgquery.SelectStmt:
			selectBlocks[node] = queryBlockID
			collectPredicateClause(statement, node.GetWhereClause(), "WHERE", queryBlockID)
			collectSelectFeatures(node, features)
			statement.SelectClauses = append(statement.SelectClauses, SelectClause{
				WherePresent: node.GetWhereClause() != nil,
				HasFrom:      len(node.GetFromClause()) > 0,
				QueryBlockID: queryBlockID, Distinct: len(node.GetDistinctClause()) > 0,
				DistinctOn: hasDistinctOn(node.GetDistinctClause()), HasOrderBy: len(node.GetSortClause()) > 0,
				DistinctOnFingerprints: distinctOnFingerprints(sql, node.GetDistinctClause()),
				OrderByFingerprints:    orderByFingerprints(sql, node.GetSortClause()),
			})
			if operation := convertSetOperation(node, queryBlockID); operation.Operation != "" {
				statement.SetOperations = append(statement.SetOperations, operation)
			}
			statement.Projection = append(statement.Projection, convertTargets(sql, node.GetTargetList(), "SELECT")...)
			extractSelectIndexShape(sql, node, statement, queryBlockID)
			for _, sort := range node.GetSortClause() {
				if fact, ok := specialIndexExpression(sql, sort.GetSortBy().GetNode(), "ORDER_BY", queryBlockID); ok {
					statement.Conditions = append(statement.Conditions, fact)
				}
			}
			statement.Conditions = append(statement.Conditions, collectConditions(sql, node.GetWhereClause(), "WHERE", queryBlockID)...)
			statement.Conditions = append(statement.Conditions, collectConditions(sql, node.GetHavingClause(), "HAVING", queryBlockID)...)
			for _, from := range node.GetFromClause() {
				statement.Conditions = append(statement.Conditions, collectJoinConditions(sql, from, queryBlockID)...)
			}
			if limit, ok := convertLimitClause(sql, node, queryBlockID); ok {
				statement.Limits = append(statement.Limits, limit)
			}
			for _, lockingNode := range node.GetLockingClause() {
				if lock := convertRowLockClause(lockingNode.GetLockingClause(), queryBlockID); lock.Strength != "" {
					statement.RowLocks = append(statement.RowLocks, lock)
				}
			}
		case *pgquery.A_Expr:
			if predicate, ok := convertPredicate(sql, node, queryBlockID); ok {
				statement.Predicates = append(statement.Predicates, predicate)
			}
		case *pgquery.InsertStmt:
			if node == root.GetInsertStmt() {
				collectInsertAudit(statement, node)
				statement.InsertColumnsSpecified = len(node.GetCols()) > 0
				statement.InsertSourcePresent = node.GetSelectStmt() != nil
				statement.InsertTargetColumnCount = len(node.GetCols())
				if source := node.GetSelectStmt().GetSelectStmt(); source != nil {
					statement.InsertSelectSource = len(source.GetValuesLists()) == 0
					for _, values := range source.GetValuesLists() {
						if list := values.GetList(); list != nil {
							statement.InsertRowValueCounts = append(statement.InsertRowValueCounts, len(list.GetItems()))
						}
					}
				}
				if conflict := node.GetOnConflictClause(); conflict != nil {
					statement.OnConflictAction = convertOnConflictAction(conflict.GetAction())
					position := int(conflict.GetLocation())
					statement.OnConflictLocation = sourceLocation(sql, position, boundedEnd(sql, position+len("ON CONFLICT")))
				}
			}
			if node.GetWithClause() != nil {
				features[FeatureCTE] = struct{}{}
			}
			if node.GetOnConflictClause() != nil {
				features[FeatureOnConflict] = struct{}{}
			}
			if len(node.GetReturningList()) > 0 {
				features[FeatureReturning] = struct{}{}
				statement.Projection = append(statement.Projection, convertTargets(sql, node.GetReturningList(), "RETURNING")...)
			}
		case *pgquery.UpdateStmt:
			statement.DMLScopes = append(statement.DMLScopes, DMLScope{
				Kind: StatementUpdate, QueryBlockID: queryBlockID, HasAdditionalSource: len(node.GetFromClause()) > 0,
			})
			if node == root.GetUpdateStmt() {
				collectAssignments(statement, node.GetTargetList(), "SET")
			}
			statement.Conditions = append(statement.Conditions, collectConditions(sql, node.GetWhereClause(), "WHERE", queryBlockID)...)
			for _, from := range node.GetFromClause() {
				statement.Conditions = append(statement.Conditions, collectJoinConditions(sql, from, queryBlockID)...)
			}
			if node.GetWithClause() != nil {
				features[FeatureCTE] = struct{}{}
			}
			if len(node.GetFromClause()) > 0 {
				features[FeatureUpdateFrom] = struct{}{}
			}
			if len(node.GetReturningList()) > 0 {
				features[FeatureReturning] = struct{}{}
				statement.Projection = append(statement.Projection, convertTargets(sql, node.GetReturningList(), "RETURNING")...)
			}
		case *pgquery.DeleteStmt:
			statement.DMLScopes = append(statement.DMLScopes, DMLScope{
				Kind: StatementDelete, QueryBlockID: queryBlockID, HasAdditionalSource: len(node.GetUsingClause()) > 0,
			})
			statement.Conditions = append(statement.Conditions, collectConditions(sql, node.GetWhereClause(), "WHERE", queryBlockID)...)
			for _, using := range node.GetUsingClause() {
				statement.Conditions = append(statement.Conditions, collectJoinConditions(sql, using, queryBlockID)...)
			}
			if node.GetWithClause() != nil {
				features[FeatureCTE] = struct{}{}
			}
			if len(node.GetUsingClause()) > 0 {
				features[FeatureDeleteUsing] = struct{}{}
			}
			if len(node.GetReturningList()) > 0 {
				features[FeatureReturning] = struct{}{}
				statement.Projection = append(statement.Projection, convertTargets(sql, node.GetReturningList(), "RETURNING")...)
			}
		case *pgquery.MergeStmt:
			features[FeatureMerge] = struct{}{}
			if node.GetWithClause() != nil {
				features[FeatureCTE] = struct{}{}
			}
			if len(node.GetReturningList()) > 0 {
				features[FeatureReturning] = struct{}{}
				statement.Projection = append(statement.Projection, convertTargets(sql, node.GetReturningList(), "RETURNING")...)
			}
		}
	})

	collectNotInOutputs(statement, subLinks, selectBlocks)
	collectColumnProvenance(statement, selectBlocks, provenanceCTEs)
	statement.outputSyntax = newOutputBindingSyntax(selectBlocks, provenanceCTEs)
	finishStaticAudit(statement)
	finishQueryExpressionReview(statement, root)
	statement.Features = make([]Feature, 0, len(features))
	for feature := range features {
		statement.Features = append(statement.Features, feature)
	}
	sort.Slice(statement.Features, func(i, j int) bool { return statement.Features[i] < statement.Features[j] })
	sort.SliceStable(statement.CTEs, func(i, j int) bool { return statement.CTEs[i].Value < statement.CTEs[j].Value })
	sort.SliceStable(statement.CTEDefinitions, func(i, j int) bool {
		if statement.CTEDefinitions[i].QueryBlockID != statement.CTEDefinitions[j].QueryBlockID {
			return statement.CTEDefinitions[i].QueryBlockID < statement.CTEDefinitions[j].QueryBlockID
		}
		return statement.CTEDefinitions[i].Name.Value < statement.CTEDefinitions[j].Name.Value
	})
	sort.SliceStable(statement.Relations, func(i, j int) bool {
		left, right := statement.Relations[i], statement.Relations[j]
		if left.Location.StartOffset != right.Location.StartOffset {
			return left.Location.StartOffset < right.Location.StartOffset
		}
		return relationKey(left) < relationKey(right)
	})
	statement.Relations = dedupeRelations(statement.Relations)
	sort.SliceStable(statement.Projection, func(i, j int) bool {
		left, right := statement.Projection[i], statement.Projection[j]
		if left.Location.StartOffset != right.Location.StartOffset {
			return left.Location.StartOffset < right.Location.StartOffset
		}
		return left.Clause < right.Clause
	})
	sort.SliceStable(statement.Predicates, func(i, j int) bool {
		return statement.Predicates[i].Column.Location.StartOffset < statement.Predicates[j].Column.Location.StartOffset
	})
	sort.SliceStable(statement.Conditions, func(i, j int) bool {
		if statement.Conditions[i].Location.StartOffset != statement.Conditions[j].Location.StartOffset {
			return statement.Conditions[i].Location.StartOffset < statement.Conditions[j].Location.StartOffset
		}
		if statement.Conditions[i].QueryBlockID != statement.Conditions[j].QueryBlockID {
			return statement.Conditions[i].QueryBlockID < statement.Conditions[j].QueryBlockID
		}
		return statement.Conditions[i].Kind < statement.Conditions[j].Kind
	})
	sort.SliceStable(statement.Limits, func(i, j int) bool {
		if statement.Limits[i].Location.StartOffset != statement.Limits[j].Location.StartOffset {
			return statement.Limits[i].Location.StartOffset < statement.Limits[j].Location.StartOffset
		}
		return statement.Limits[i].QueryBlockID < statement.Limits[j].QueryBlockID
	})
	sort.SliceStable(statement.RowLocks, func(i, j int) bool {
		if statement.RowLocks[i].QueryBlockID != statement.RowLocks[j].QueryBlockID {
			return statement.RowLocks[i].QueryBlockID < statement.RowLocks[j].QueryBlockID
		}
		if statement.RowLocks[i].Strength != statement.RowLocks[j].Strength {
			return statement.RowLocks[i].Strength < statement.RowLocks[j].Strength
		}
		return statement.RowLocks[i].WaitPolicy < statement.RowLocks[j].WaitPolicy
	})
	statement.NativeNodeTypes = make([]string, 0, len(nodeTypes))
	for nodeType := range nodeTypes {
		statement.NativeNodeTypes = append(statement.NativeNodeTypes, nodeType)
	}
	sort.Strings(statement.NativeNodeTypes)
	return statement, nil
}

func collectSelectFeatures(node *pgquery.SelectStmt, features map[Feature]struct{}) {
	if node.GetWithClause() != nil {
		features[FeatureCTE] = struct{}{}
		features[FeatureSubquery] = struct{}{}
	}
	if node.GetOp() != pgquery.SetOperation_SETOP_NONE {
		features[FeatureSetOperation] = struct{}{}
	}
	if hasDistinctOn(node.GetDistinctClause()) {
		features[FeatureDistinctOn] = struct{}{}
	}
	if len(node.GetLockingClause()) > 0 {
		features[FeatureRowLocking] = struct{}{}
	}
}

func extractSelectIndexShape(sql string, selectNode *pgquery.SelectStmt, statement *Statement, queryBlockID int) {
	if selectNode == nil || statement == nil {
		return
	}
	for _, node := range selectNode.GetTargetList() {
		target := node.GetResTarget()
		if target == nil || target.GetVal() == nil {
			continue
		}
		// Direct columns (including stars) need no reflective expression walk.
		// Keep their source position and block identity on the same path as
		// column references found inside expressions below.
		if column := target.GetVal().GetColumnRef(); column != nil {
			if !columnHasStar(column) {
				if reference, ok := convertColumnReference(sql, column); ok {
					reference.QueryBlockID = queryBlockID
					statement.ProjectionColumns = append(statement.ProjectionColumns, reference)
				}
			}
			continue
		}
		// Every physical input of a projection expression is needed for
		// covering-index design. Nested query blocks collect their own inputs.
		walkQueryExpressionNode(target.GetVal().ProtoReflect(), func(message protoreflect.Message) {
			column, ok := message.Interface().(*pgquery.ColumnRef)
			if !ok || columnHasStar(column) {
				return
			}
			if reference, ok := convertColumnReference(sql, column); ok {
				reference.QueryBlockID = queryBlockID
				statement.ProjectionColumns = append(statement.ProjectionColumns, reference)
			}
		})
	}
	for _, node := range selectNode.GetGroupClause() {
		statement.GroupByTerms = append(statement.GroupByTerms, convertClauseTerm(sql, node, "GROUP_BY", queryBlockID))
	}
	for _, node := range selectNode.GetSortClause() {
		sortBy := node.GetSortBy()
		if sortBy == nil || sortBy.GetNode() == nil {
			continue
		}
		term := convertClauseTerm(sql, sortBy.GetNode(), "ORDER_BY", queryBlockID)
		term.Direction = "ASC"
		if sortBy.GetSortbyDir() == pgquery.SortByDir_SORTBY_DESC {
			term.Direction = "DESC"
		} else if sortBy.GetSortbyDir() == pgquery.SortByDir_SORTBY_USING {
			term.Direction = "USING"
		}
		statement.OrderByTerms = append(statement.OrderByTerms, term)
		column, ok := convertColumnReference(sql, sortBy.GetNode().GetColumnRef())
		if !ok || sortBy.GetSortbyDir() == pgquery.SortByDir_SORTBY_USING {
			continue
		}
		column, ok = resolveOrderOutputColumn(sql, selectNode, column)
		if !ok {
			continue
		}
		column.QueryBlockID = queryBlockID
		direction := "ASC"
		if sortBy.GetSortbyDir() == pgquery.SortByDir_SORTBY_DESC {
			direction = "DESC"
		}
		nulls := "NULLS LAST"
		switch sortBy.GetSortbyNulls() {
		case pgquery.SortByNulls_SORTBY_NULLS_FIRST:
			nulls = "NULLS FIRST"
		case pgquery.SortByNulls_SORTBY_NULLS_LAST:
			nulls = "NULLS LAST"
		default:
			if direction == "DESC" {
				nulls = "NULLS FIRST"
			}
		}
		statement.OrderBy = append(statement.OrderBy, OrderTerm{Column: column, Direction: direction, Nulls: nulls, QueryBlockID: queryBlockID})
	}
}

func convertClauseTerm(sql string, node *pgquery.Node, clause string, queryBlockID int) ClauseTerm {
	result := ClauseTerm{Kind: ClauseTermExpression, QueryBlockID: queryBlockID, Clause: clause}
	if node == nil {
		result.Location = sourceLocation(sql, 0, len(sql))
		return result
	}
	if column, ok := convertColumnReference(sql, node.GetColumnRef()); ok {
		column.QueryBlockID = queryBlockID
		result.Kind = ClauseTermColumn
		result.Column = column
		result.Location = column.Location
		return result
	}
	if constant := node.GetAConst(); constant != nil {
		position := int(constant.GetLocation())
		result.Kind = ClauseTermConstant
		result.Positional = constant.GetIval() != nil
		result.Location = sourceLocation(sql, position, boundedEnd(sql, position+literalLength(sql, position)))
		return result
	}
	if function := node.GetFuncCall(); function != nil {
		position := int(function.GetLocation())
		result.Kind = ClauseTermFunction
		result.Function = functionName(function)
		result.Location = sourceLocation(sql, position, boundedEnd(sql, position+len(result.Function)))
		return result
	}
	position := 0
	if expression := node.GetAExpr(); expression != nil {
		position = int(expression.GetLocation())
	}
	result.Location = sourceLocation(sql, position, boundedEnd(sql, position+1))
	return result
}

func convertJoinClause(sql string, join *pgquery.JoinExpr, queryBlockID int) JoinClause {
	result := JoinClause{QueryBlockID: queryBlockID}
	if join == nil {
		result.Location = sourceLocation(sql, 0, len(sql))
		return result
	}
	result.Natural = join.GetIsNatural()
	result.HasUsing = len(join.GetUsingClause()) > 0
	result.Lateral = joinRightLateral(join.GetRarg())
	result.Cross = !result.Natural && !result.HasUsing && !result.Lateral && join.GetQuals() == nil
	position := joinRightLocation(join.GetRarg())
	result.Location = sourceLocation(sql, position, boundedEnd(sql, position+1))
	if join.GetQuals() == nil {
		return result
	}
	walkConditionMessage(join.GetQuals().ProtoReflect(), false, func(message protoreflect.Message, _ bool) {
		column, ok := message.Interface().(*pgquery.ColumnRef)
		if !ok {
			return
		}
		reference, ok := convertColumnReference(sql, column)
		if !ok || reference.Relation.Value != "" {
			return
		}
		reference.QueryBlockID = queryBlockID
		result.UnqualifiedColumns = append(result.UnqualifiedColumns, reference)
	})
	sort.SliceStable(result.UnqualifiedColumns, func(i, j int) bool {
		return result.UnqualifiedColumns[i].Location.StartOffset < result.UnqualifiedColumns[j].Location.StartOffset
	})
	return result
}

func joinRightLocation(node *pgquery.Node) int {
	if node == nil {
		return 0
	}
	if relation := node.GetRangeVar(); relation != nil {
		return int(relation.GetLocation())
	}
	if join := node.GetJoinExpr(); join != nil {
		return joinRightLocation(join.GetRarg())
	}
	return 0
}

func joinRightLateral(node *pgquery.Node) bool {
	if node == nil {
		return false
	}
	if subselect := node.GetRangeSubselect(); subselect != nil {
		return subselect.GetLateral()
	}
	if function := node.GetRangeFunction(); function != nil {
		return function.GetLateral()
	}
	return false
}

func functionName(function *pgquery.FuncCall) string {
	if function == nil {
		return ""
	}
	parts := make([]string, 0, len(function.GetFuncname()))
	for _, name := range function.GetFuncname() {
		if value := name.GetString_(); value != nil {
			parts = append(parts, value.GetSval())
		}
	}
	return strings.Join(parts, ".")
}

func convertLimitClause(sql string, node *pgquery.SelectStmt, queryBlockID int) (LimitClause, bool) {
	if node == nil || (node.GetLimitCount() == nil && node.GetLimitOffset() == nil) {
		return LimitClause{}, false
	}
	result := LimitClause{
		QueryBlockID:  queryBlockID,
		CountPresent:  node.GetLimitCount() != nil,
		OffsetPresent: node.GetLimitOffset() != nil,
		HasOrderBy:    len(node.GetSortClause()) > 0,
	}
	start, end := len(sql), 0
	if count := node.GetLimitCount(); count != nil {
		if constant := count.GetAConst(); constant != nil {
			position := int(constant.GetLocation())
			start, end = position, boundedEnd(sql, position+literalLength(sql, position))
			if constant.GetIsnull() {
				result.All = true
			} else if count, ok := integerConstantValue(constant); ok {
				result.CountKnown = true
				result.Count = count
			}
		}
	}
	if offset := node.GetLimitOffset(); offset != nil {
		if constant := offset.GetAConst(); constant != nil {
			position := int(constant.GetLocation())
			if position < start {
				start = position
			}
			if offsetEnd := boundedEnd(sql, position+literalLength(sql, position)); offsetEnd > end {
				end = offsetEnd
			}
			if !constant.GetIsnull() {
				if offset, ok := integerConstantValue(constant); ok {
					result.OffsetKnown = true
					result.Offset = offset
				}
			}
		}
	}
	if start == len(sql) {
		start = 0
		end = len(sql)
	}
	result.Location = sourceLocation(sql, start, end)
	return result, true
}

func literalLength(sql string, start int) int {
	if start < 0 || start >= len(sql) {
		return 0
	}
	end := start
	for end < len(sql) {
		r, size := utf8.DecodeRuneInString(sql[end:])
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.') {
			break
		}
		end += size
	}
	return end - start
}

func integerConstantValue(constant *pgquery.A_Const) (int64, bool) {
	if constant == nil || constant.GetIsnull() {
		return 0, false
	}
	if integer := constant.GetIval(); integer != nil {
		return int64(integer.GetIval()), true
	}
	if numeric := constant.GetFval(); numeric != nil {
		value := numeric.GetFval()
		if strings.ContainsAny(value, ".eE") {
			return 0, false
		}
		parsed, err := strconv.ParseInt(value, 10, 64)
		return parsed, err == nil
	}
	return 0, false
}

func convertRowLockClause(node *pgquery.LockingClause, queryBlockID int) RowLockClause {
	if node == nil {
		return RowLockClause{}
	}
	result := RowLockClause{QueryBlockID: queryBlockID}
	switch node.GetStrength() {
	case pgquery.LockClauseStrength_LCS_FORKEYSHARE:
		result.Strength = "FOR KEY SHARE"
	case pgquery.LockClauseStrength_LCS_FORSHARE:
		result.Strength = "FOR SHARE"
	case pgquery.LockClauseStrength_LCS_FORNOKEYUPDATE:
		result.Strength = "FOR NO KEY UPDATE"
	case pgquery.LockClauseStrength_LCS_FORUPDATE:
		result.Strength = "FOR UPDATE"
	}
	switch node.GetWaitPolicy() {
	case pgquery.LockWaitPolicy_LockWaitError:
		result.WaitPolicy = "NOWAIT"
	case pgquery.LockWaitPolicy_LockWaitSkip:
		result.WaitPolicy = "SKIP LOCKED"
	}
	return result
}

func collectJoinConditions(sql string, node *pgquery.Node, queryBlockID int) []Condition {
	if node == nil {
		return nil
	}
	join := node.GetJoinExpr()
	if join == nil {
		return nil
	}
	result := collectConditions(sql, join.GetQuals(), "JOIN_ON", queryBlockID)
	result = append(result, collectJoinConditions(sql, join.GetLarg(), queryBlockID)...)
	result = append(result, collectJoinConditions(sql, join.GetRarg(), queryBlockID)...)
	return result
}

func collectConditions(sql string, node *pgquery.Node, clause string, queryBlockID int) []Condition {
	if node == nil {
		return nil
	}
	result := collectIndexPredicates(sql, node, clause, queryBlockID)
	result = append(result, collectSubqueryLookupConditions(sql, node, clause, queryBlockID)...)
	result = append(result, collectSpecialIndexConditions(sql, node, clause, queryBlockID)...)
	walkConditionMessage(node.ProtoReflect(), false, func(message protoreflect.Message, negated bool) {
		switch value := message.Interface().(type) {
		case *pgquery.A_Expr:
			result = append(result, conditionsFromExpression(sql, value, clause, queryBlockID, negated)...)
		case *pgquery.BoolExpr:
			if condition, ok := conditionFromORExpression(sql, value, clause, queryBlockID); ok {
				result = append(result, condition)
			}
		case *pgquery.SubLink:
			result = append(result, conditionsFromSubLink(sql, value, clause, queryBlockID, negated)...)
		}
	})
	return result
}

func comparisonValueType(node *pgquery.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	if cast := node.GetTypeCast(); cast != nil {
		if cast.GetTypeName() == nil || len(cast.GetTypeName().GetNames()) == 0 {
			return "", false
		}
		parts := make([]string, 0, len(cast.GetTypeName().GetNames()))
		for _, name := range cast.GetTypeName().GetNames() {
			if value := name.GetString_(); value != nil {
				parts = append(parts, canonicalIdentifier(value.GetSval()))
			}
		}
		if len(parts) == 0 {
			return "", false
		}
		return strings.Join(parts, ".") + strings.Repeat("[]", len(cast.GetTypeName().GetArrayBounds())), true
	}
	constant := node.GetAConst()
	if constant == nil || constant.GetIsnull() {
		return "", false
	}
	if constant.GetIval() != nil {
		return "integer", false
	}
	if constant.GetFval() != nil {
		return "numeric", false
	}
	if constant.GetBoolval() != nil {
		return "boolean", false
	}
	if constant.GetSval() != nil {
		return "unknown", false
	}
	return "", false
}

func walkConditionMessage(message protoreflect.Message, negated bool, visit func(protoreflect.Message, bool)) {
	if !message.IsValid() {
		return
	}
	if _, nestedSelect := message.Interface().(*pgquery.SelectStmt); nestedSelect {
		return
	}
	visit(message, negated)
	if subLink, ok := message.Interface().(*pgquery.SubLink); ok {
		if subLink.GetTestexpr() != nil {
			walkConditionMessage(subLink.GetTestexpr().ProtoReflect(), negated, visit)
		}
		return
	}
	if message.Descriptor() == nodeMessageDescriptor {
		oneofs := message.Descriptor().Oneofs()
		if oneofs.Len() == 1 {
			if field := message.WhichOneof(oneofs.Get(0)); field != nil && field.Kind() == protoreflect.MessageKind {
				walkConditionMessage(message.Get(field).Message(), negated, visit)
			}
		}
		return
	}
	fields := message.Descriptor().Fields()
	childNegated := negated
	if boolean, ok := message.Interface().(*pgquery.BoolExpr); ok && boolean.GetBoolop() == pgquery.BoolExprType_NOT_EXPR {
		childNegated = !negated
	}
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if !message.Has(field) {
			continue
		}
		value := message.Get(field)
		if field.IsList() && field.Kind() == protoreflect.MessageKind {
			list := value.List()
			for j := 0; j < list.Len(); j++ {
				walkConditionMessage(list.Get(j).Message(), childNegated, visit)
			}
			continue
		}
		if field.Kind() == protoreflect.MessageKind {
			walkConditionMessage(value.Message(), childNegated, visit)
		}
	}
}

func conditionsFromExpression(sql string, expression *pgquery.A_Expr, clause string, queryBlockID int, negated bool) []Condition {
	if expression == nil {
		return nil
	}
	column, columnOK := convertColumnReference(sql, expression.GetLexpr().GetColumnRef())
	if !columnOK {
		column, columnOK = convertColumnReference(sql, expression.GetRexpr().GetColumnRef())
	}
	if columnOK {
		column.QueryBlockID = queryBlockID
	}
	operator := expressionOperator(expression)
	location := expressionConditionLocation(sql, expression, column)
	inNegated := negated || (expression.GetKind() == pgquery.A_Expr_Kind_AEXPR_IN && (operator == "<>" || operator == "!="))
	base := Condition{QueryBlockID: queryBlockID, Clause: clause, Column: column, Operator: operator, Negated: inNegated, Location: location}
	result := make([]Condition, 0, 3)
	if predicateComparisonOperator(expression, operator) && columnOK {
		leftColumn := expression.GetLexpr().GetColumnRef() != nil
		rightColumn := expression.GetRexpr().GetColumnRef() != nil
		if leftColumn != rightColumn {
			value := expression.GetRexpr()
			if !leftColumn {
				value = expression.GetLexpr()
			}
			if valueType, explicit := comparisonValueType(value); valueType != "" {
				condition := base
				condition.Kind = ConditionTypedValueComparison
				condition.ValueType = valueType
				condition.ValueExplicit = explicit
				result = append(result, condition)
			}
		}
	}
	if predicateComparisonOperator(expression, operator) {
		left, leftOK := convertColumnReference(sql, expression.GetLexpr().GetColumnRef())
		right, rightOK := convertColumnReference(sql, expression.GetRexpr().GetColumnRef())
		if leftOK && rightOK && sameColumnReference(left, right) {
			left.QueryBlockID = queryBlockID
			condition := base
			condition.Kind = ConditionSameColumnComparison
			condition.Column = left
			condition.Location = left.Location
			result = append(result, condition)
		}
	}
	if predicateComparisonOperator(expression, operator) {
		if complexColumn, ok := complexOperandColumn(sql, expression.GetLexpr(), queryBlockID); ok {
			condition := base
			condition.Kind = ConditionPredicateExpression
			condition.Column = complexColumn
			condition.Location = complexColumn.Location
			result = append(result, condition)
		} else if complexColumn, ok := complexOperandColumn(sql, expression.GetRexpr(), queryBlockID); ok {
			condition := base
			condition.Kind = ConditionPredicateExpression
			condition.Column = complexColumn
			condition.Location = complexColumn.Location
			result = append(result, condition)
		}
	}

	if expression.GetKind() == pgquery.A_Expr_Kind_AEXPR_IN && columnOK {
		if list := expression.GetRexpr().GetList(); list != nil {
			condition := base
			condition.Kind = ConditionINList
			condition.ValueCount = len(list.GetItems())
			for _, item := range list.GetItems() {
				if isNullConstant(item) {
					condition.ContainsNull = true
					break
				}
			}
			result = append(result, condition)
		}
	}
	if (expression.GetKind() == pgquery.A_Expr_Kind_AEXPR_LIKE || expression.GetKind() == pgquery.A_Expr_Kind_AEXPR_ILIKE) && columnOK {
		if pattern, ok := stringConstant(expression.GetRexpr()); ok {
			condition := base
			condition.Kind = ConditionLikePattern
			condition.Pattern = pattern
			if expression.GetKind() == pgquery.A_Expr_Kind_AEXPR_ILIKE {
				condition.Operator = "ILIKE"
			} else {
				condition.Operator = "LIKE"
			}
			if strings.HasPrefix(operator, "!") {
				condition.Operator = "NOT " + condition.Operator
			}
			result = append(result, condition)
		}
	}
	if columnOK {
		if literal, ok := stringConstant(expression.GetRexpr()); ok && strings.TrimSpace(literal) != literal {
			condition := base
			condition.Kind = ConditionStringPadding
			condition.Pattern = literal
			start := int(expression.GetRexpr().GetAConst().GetLocation())
			condition.Location = sourceLocation(sql, start, boundedEnd(sql, start+1))
			result = append(result, condition)
		}
	}
	if (operator == "=" || operator == "<>" || operator == "!=") &&
		(isNullConstant(expression.GetLexpr()) || isNullConstant(expression.GetRexpr())) && columnOK {
		condition := base
		condition.Kind = ConditionNullComparison
		result = append(result, condition)
	}
	if value, ok := constantComparisonValue(expression); ok {
		condition := base
		condition.Kind = ConditionConstantComparison
		condition.ConstantKnown = true
		condition.ConstantValue = value
		result = append(result, condition)
	}
	return result
}

func sameColumnReference(left, right ColumnReference) bool {
	return left.Schema.Value == right.Schema.Value &&
		left.Relation.Value == right.Relation.Value &&
		left.Column.Value != "" && left.Column.Value == right.Column.Value
}

func predicateComparisonOperator(expression *pgquery.A_Expr, operator string) bool {
	if expression == nil || expression.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP {
		return false
	}
	switch operator {
	case "=", "<>", "!=", "<", "<=", ">", ">=":
		return true
	default:
		return false
	}
}

func complexOperandColumn(sql string, node *pgquery.Node, queryBlockID int) (ColumnReference, bool) {
	if node == nil || node.GetColumnRef() != nil {
		return ColumnReference{}, false
	}
	return firstColumnReference(sql, node, queryBlockID)
}

func firstColumnReference(sql string, node *pgquery.Node, queryBlockID int) (ColumnReference, bool) {
	if node == nil {
		return ColumnReference{}, false
	}
	var result ColumnReference
	found := false
	walkConditionMessage(node.ProtoReflect(), false, func(message protoreflect.Message, _ bool) {
		if found {
			return
		}
		column, ok := message.Interface().(*pgquery.ColumnRef)
		if !ok {
			return
		}
		result, found = convertColumnReference(sql, column)
		result.QueryBlockID = queryBlockID
	})
	return result, found
}

func conditionFromORExpression(sql string, expression *pgquery.BoolExpr, clause string, queryBlockID int) (Condition, bool) {
	if expression == nil || expression.GetBoolop() != pgquery.BoolExprType_OR_EXPR {
		return Condition{}, false
	}
	relationSet := make(map[string]struct{})
	for _, argument := range expression.GetArgs() {
		if argument == nil {
			continue
		}
		walkConditionMessage(argument.ProtoReflect(), false, func(message protoreflect.Message, _ bool) {
			column, ok := message.Interface().(*pgquery.ColumnRef)
			if !ok {
				return
			}
			reference, ok := convertColumnReference(sql, column)
			if ok && reference.Relation.Value != "" {
				relationSet[reference.Relation.Value] = struct{}{}
			}
		})
	}
	if len(relationSet) < 2 {
		return Condition{}, false
	}
	relations := make([]string, 0, len(relationSet))
	for relation := range relationSet {
		relations = append(relations, relation)
	}
	sort.Strings(relations)
	position := int(expression.GetLocation())
	return Condition{
		Kind: ConditionORDifferentRelations, QueryBlockID: queryBlockID, Clause: clause,
		Relations: relations, Location: sourceLocation(sql, position, boundedEnd(sql, position+2)),
	}, true
}

func conditionsFromSubLink(sql string, subLink *pgquery.SubLink, clause string, queryBlockID int, negated bool) []Condition {
	if subLink == nil {
		return nil
	}
	position := int(subLink.GetLocation())
	location := sourceLocation(sql, position, boundedEnd(sql, position+2))
	operator := subLinkOperator(subLink)
	column, columnOK := convertColumnReference(sql, subLink.GetTestexpr().GetColumnRef())
	if columnOK {
		column.QueryBlockID = queryBlockID
	}
	result := make([]Condition, 0, 2)
	if subLink.GetSubLinkType() == pgquery.SubLinkType_EXPR_SUBLINK {
		result = append(result, Condition{
			Kind: ConditionScalarSubquery, QueryBlockID: queryBlockID, Clause: clause,
			Operator: operator, Location: location,
		})
	}
	quantified := subLink.GetSubLinkType() == pgquery.SubLinkType_ANY_SUBLINK || subLink.GetSubLinkType() == pgquery.SubLinkType_ALL_SUBLINK
	if quantified && columnOK {
		selectNode := subLink.GetSubselect().GetSelectStmt()
		if selectNode != nil && selectNode.GetWhereClause() == nil && selectNode.GetOp() == pgquery.SetOperation_SETOP_NONE && len(selectNode.GetFromClause()) > 0 && len(selectNode.GetValuesLists()) == 0 {
			result = append(result, Condition{
				Kind: ConditionSubqueryWithoutWhere, QueryBlockID: queryBlockID, Clause: clause,
				Column: column, Operator: operator, Location: location,
			})
		}
	}
	notIn := (negated && subLink.GetSubLinkType() == pgquery.SubLinkType_ANY_SUBLINK && (operator == "" || operator == "=")) ||
		(!negated && subLink.GetSubLinkType() == pgquery.SubLinkType_ALL_SUBLINK && (operator == "<>" || operator == "!="))
	if notIn {
		result = append(result, Condition{
			Kind: ConditionNotInSubquery, QueryBlockID: queryBlockID, Clause: clause,
			Column: column, Operator: operator, Location: location,
		})
	}
	return result
}

func subLinkOperator(subLink *pgquery.SubLink) string {
	if subLink == nil {
		return ""
	}
	for _, name := range subLink.GetOperName() {
		if value := name.GetString_(); value != nil {
			return value.GetSval()
		}
	}
	return ""
}

func stringConstant(node *pgquery.Node) (string, bool) {
	if node == nil || node.GetAConst() == nil || node.GetAConst().GetSval() == nil {
		return "", false
	}
	return node.GetAConst().GetSval().GetSval(), true
}

func constantComparisonValue(expression *pgquery.A_Expr) (bool, bool) {
	if expression == nil {
		return false, false
	}
	operator := expressionOperator(expression)
	leftInteger, leftIntegerOK := integerNodeValue(expression.GetLexpr())
	rightInteger, rightIntegerOK := integerNodeValue(expression.GetRexpr())
	if leftIntegerOK && rightIntegerOK {
		switch operator {
		case "=":
			return leftInteger == rightInteger, true
		case "<>", "!=":
			return leftInteger != rightInteger, true
		case "<":
			return leftInteger < rightInteger, true
		case "<=":
			return leftInteger <= rightInteger, true
		case ">":
			return leftInteger > rightInteger, true
		case ">=":
			return leftInteger >= rightInteger, true
		}
	}
	leftBoolean, leftBooleanOK := booleanNodeValue(expression.GetLexpr())
	rightBoolean, rightBooleanOK := booleanNodeValue(expression.GetRexpr())
	if leftBooleanOK && rightBooleanOK {
		switch operator {
		case "=":
			return leftBoolean == rightBoolean, true
		case "<>", "!=":
			return leftBoolean != rightBoolean, true
		}
	}
	return false, false
}

func integerNodeValue(node *pgquery.Node) (int64, bool) {
	if node == nil || node.GetAConst() == nil {
		return 0, false
	}
	return integerConstantValue(node.GetAConst())
}

func booleanNodeValue(node *pgquery.Node) (bool, bool) {
	if node == nil || node.GetAConst() == nil || node.GetAConst().GetBoolval() == nil {
		return false, false
	}
	return node.GetAConst().GetBoolval().GetBoolval(), true
}

func expressionConditionLocation(sql string, expression *pgquery.A_Expr, column ColumnReference) Location {
	if column.Column.Value != "" {
		return column.Location
	}
	position := int(expression.GetLocation())
	return sourceLocation(sql, position, boundedEnd(sql, position+1))
}

func convertPredicate(sql string, expression *pgquery.A_Expr, queryBlockID int) (Predicate, bool) {
	if expression == nil {
		return Predicate{}, false
	}
	left, leftOK := convertColumnReference(sql, expression.GetLexpr().GetColumnRef())
	right, rightOK := convertColumnReference(sql, expression.GetRexpr().GetColumnRef())
	if !leftOK && !rightOK {
		return Predicate{}, false
	}
	left.QueryBlockID = queryBlockID
	right.QueryBlockID = queryBlockID
	operator := expressionOperator(expression)
	if !leftOK {
		left = right
		operator = reverseOperator(operator)
	}
	kind := PredicateOther
	switch operator {
	case "=":
		kind = PredicateEquality
	case "<", "<=", ">", ">=":
		kind = PredicateRange
	}
	result := Predicate{
		Column: left, Operator: operator, Kind: kind, ColumnComparison: leftOK && rightOK,
		NullComparison: (operator == "=" || operator == "<>" || operator == "!=") &&
			(isNullConstant(expression.GetLexpr()) || isNullConstant(expression.GetRexpr())),
		Location: left.Location,
	}
	if leftOK && rightOK {
		result.RightColumn = right
	}
	if result.NullComparison {
		nullPosition := nullConstantLocation(expression.GetLexpr())
		if nullPosition < 0 {
			nullPosition = nullConstantLocation(expression.GetRexpr())
		}
		start, end := result.Column.Location.StartOffset, result.Column.Location.EndOffset
		if nullPosition >= 0 {
			if nullPosition < start {
				start = nullPosition
			}
			if nullEnd := boundedEnd(sql, nullPosition+4); nullEnd > end {
				end = nullEnd
			}
		}
		result.Location = sourceLocation(sql, start, end)
	}
	return result, true
}

func isNullConstant(node *pgquery.Node) bool {
	return node != nil && node.GetAConst() != nil && node.GetAConst().GetIsnull()
}

func nullConstantLocation(node *pgquery.Node) int {
	if !isNullConstant(node) {
		return -1
	}
	return int(node.GetAConst().GetLocation())
}

func expressionOperator(expression *pgquery.A_Expr) string {
	// PostgreSQL stores '=' in the name for DISTINCT comparison nodes, but
	// their NULL truth table is different from an ordinary equality operator.
	switch expression.GetKind() {
	case pgquery.A_Expr_Kind_AEXPR_DISTINCT:
		return "IS DISTINCT FROM"
	case pgquery.A_Expr_Kind_AEXPR_NOT_DISTINCT:
		return "IS NOT DISTINCT FROM"
	}
	for _, name := range expression.GetName() {
		if value := name.GetString_(); value != nil {
			return value.GetSval()
		}
	}
	return expression.GetKind().String()
}

func reverseOperator(operator string) string {
	switch operator {
	case "<":
		return ">"
	case "<=":
		return ">="
	case ">":
		return "<"
	case ">=":
		return "<="
	default:
		return operator
	}
}

func convertColumnReference(sql string, column *pgquery.ColumnRef) (ColumnReference, bool) {
	if column == nil || len(column.GetFields()) == 0 || columnHasStar(column) {
		return ColumnReference{}, false
	}
	start := int(column.GetLocation())
	identifiers, end := scanQualifiedIdentifiers(sql, start)
	if len(identifiers) == 0 {
		return ColumnReference{}, false
	}
	values := make([]string, 0, len(column.GetFields()))
	for _, field := range column.GetFields() {
		if value := field.GetString_(); value != nil {
			values = append(values, value.GetSval())
		}
	}
	if len(values) == 0 {
		return ColumnReference{}, false
	}
	for i := range identifiers {
		valueIndex := len(values) - len(identifiers) + i
		if valueIndex >= 0 && valueIndex < len(values) {
			applyIdentifierValue(&identifiers[i], values[valueIndex])
		}
	}
	result := ColumnReference{Location: sourceLocation(sql, start, end)}
	switch len(identifiers) {
	case 1:
		result.Column = identifiers[0]
	case 2:
		result.Relation = identifiers[0]
		result.Column = identifiers[1]
	default:
		result.Schema = identifiers[len(identifiers)-3]
		result.Relation = identifiers[len(identifiers)-2]
		result.Column = identifiers[len(identifiers)-1]
	}
	return result, true
}

func hasDistinctOn(nodes []*pgquery.Node) bool {
	for _, node := range nodes {
		if node != nil && node.GetNode() != nil {
			return true
		}
	}
	return false
}

func convertTargets(sql string, nodes []*pgquery.Node, clause string) []Expression {
	result := make([]Expression, 0, len(nodes))
	for _, node := range nodes {
		target := node.GetResTarget()
		if target == nil {
			continue
		}
		expression := Expression{
			Kind:     ExpressionOther,
			Clause:   clause,
			Location: sourceLocation(sql, int(target.GetLocation()), boundedEnd(sql, int(target.GetLocation())+1)),
		}
		column := target.GetVal().GetColumnRef()
		if column != nil && columnHasStar(column) {
			star := findStar(sql, int(column.GetLocation()))
			expression.Kind = ExpressionStar
			expression.Location = sourceLocation(sql, star, boundedEnd(sql, star+1))
			expression.Qualifier = columnQualifier(sql, column)
		}
		result = append(result, expression)
	}
	return result
}

func columnHasStar(column *pgquery.ColumnRef) bool {
	for _, field := range column.GetFields() {
		if field != nil && field.GetAStar() != nil {
			return true
		}
	}
	return false
}

func columnQualifier(sql string, column *pgquery.ColumnRef) []Identifier {
	result := make([]Identifier, 0, len(column.GetFields()))
	position := int(column.GetLocation())
	for _, field := range column.GetFields() {
		if field == nil || field.GetAStar() != nil {
			break
		}
		value := field.GetString_()
		if value == nil {
			continue
		}
		identifier, end := scanIdentifier(sql, position)
		if identifier.Value == "" {
			identifier.Value = value.GetSval()
			identifier.Original = value.GetSval()
		}
		result = append(result, identifier)
		position = skipDot(sql, end)
	}
	return result
}

func firstParamRef(node *pgquery.Node, sql string) *ParameterizedSQLError {
	var result *ParameterizedSQLError
	walkNode(node, func(message protoreflect.Message) {
		if result != nil {
			return
		}
		parameter, ok := message.Interface().(*pgquery.ParamRef)
		if !ok {
			return
		}
		start := int(parameter.GetLocation())
		end := start + 1
		for end < len(sql) && sql[end] >= '0' && sql[end] <= '9' {
			end++
		}
		result = &ParameterizedSQLError{
			Number:   int(parameter.GetNumber()),
			Location: sourceLocation(sql, start, end),
		}
	})
	return result
}

func walkNode(node *pgquery.Node, visit func(protoreflect.Message)) {
	if node == nil {
		return
	}
	walkMessage(node.ProtoReflect(), visit)
}

func walkMessage(message protoreflect.Message, visit func(protoreflect.Message)) {
	if !message.IsValid() {
		return
	}
	visit(message)
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.IsList() && field.Kind() == protoreflect.MessageKind {
			list := value.List()
			for i := 0; i < list.Len(); i++ {
				walkMessage(list.Get(i).Message(), visit)
			}
			return true
		}
		if field.Kind() == protoreflect.MessageKind {
			walkMessage(value.Message(), visit)
		}
		return true
	})
}

type queryBlockWalkState struct {
	rootStatement any
	nextID        int
	blocks        []QueryBlock
}

func walkNodeByQueryBlock(node *pgquery.Node, visit func(protoreflect.Message, int)) []QueryBlock {
	state := &queryBlockWalkState{
		rootStatement: nativeStatement(node),
		nextID:        1,
		blocks:        []QueryBlock{{ID: 0, ParentID: -1, Origin: QueryBlockRoot}},
	}
	if node != nil {
		walkMessageByQueryBlock(node.ProtoReflect(), 0, QueryBlockRoot, state, visit)
	}
	return state.blocks
}

func walkMessageByQueryBlock(message protoreflect.Message, currentBlock int, origin QueryBlockOrigin, state *queryBlockWalkState, visit func(protoreflect.Message, int)) {
	if !message.IsValid() {
		return
	}
	blockID := currentBlock
	if nativeStatementKind(message.Interface()) != "" && message.Interface() != state.rootStatement {
		blockID = state.nextID
		state.nextID++
		if origin == "" || origin == QueryBlockRoot {
			origin = QueryBlockOther
		}
		state.blocks = append(state.blocks, QueryBlock{ID: blockID, ParentID: currentBlock, Origin: origin})
	}
	visit(message, blockID)
	if message.Descriptor() == nodeMessageDescriptor {
		oneofs := message.Descriptor().Oneofs()
		if oneofs.Len() == 1 {
			if field := message.WhichOneof(oneofs.Get(0)); field != nil && field.Kind() == protoreflect.MessageKind {
				walkMessageByQueryBlock(message.Get(field).Message(), blockID, origin, state, visit)
			}
		}
		return
	}
	fields := message.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if !message.Has(field) {
			continue
		}
		value := message.Get(field)
		if field.IsList() && field.Kind() == protoreflect.MessageKind {
			list := value.List()
			for j := 0; j < list.Len(); j++ {
				walkMessageByQueryBlock(list.Get(j).Message(), blockID, childQueryBlockOrigin(message.Interface(), field.Name(), origin), state, visit)
			}
			continue
		}
		if field.Kind() == protoreflect.MessageKind {
			walkMessageByQueryBlock(value.Message(), blockID, childQueryBlockOrigin(message.Interface(), field.Name(), origin), state, visit)
		}
	}
}

func childQueryBlockOrigin(parent any, field protoreflect.Name, fallback QueryBlockOrigin) QueryBlockOrigin {
	switch parent.(type) {
	case *pgquery.RangeSubselect:
		if field == "subquery" {
			return QueryBlockDerived
		}
	case *pgquery.SubLink:
		if field == "subselect" {
			return QueryBlockSubLink
		}
	case *pgquery.CommonTableExpr:
		if field == "ctequery" {
			return QueryBlockCTE
		}
	case *pgquery.SelectStmt:
		if field == "larg" || field == "rarg" {
			return QueryBlockSetBranch
		}
	case *pgquery.InsertStmt:
		if field == "select_stmt" {
			return QueryBlockInsertSource
		}
	}
	return fallback
}

func convertOnConflictAction(action pgquery.OnConflictAction) OnConflictAction {
	switch action {
	case pgquery.OnConflictAction_ONCONFLICT_NOTHING:
		return OnConflictNothing
	case pgquery.OnConflictAction_ONCONFLICT_UPDATE:
		return OnConflictUpdate
	default:
		return OnConflictNone
	}
}

func convertSetOperation(node *pgquery.SelectStmt, queryBlockID int) SetOperationTerm {
	if node == nil {
		return SetOperationTerm{}
	}
	result := SetOperationTerm{QueryBlockID: queryBlockID, All: node.GetAll()}
	switch node.GetOp() {
	case pgquery.SetOperation_SETOP_UNION:
		result.Operation = "UNION"
	case pgquery.SetOperation_SETOP_INTERSECT:
		result.Operation = "INTERSECT"
	case pgquery.SetOperation_SETOP_EXCEPT:
		result.Operation = "EXCEPT"
	}
	return result
}

func rootNodeType(node *pgquery.Node) string {
	if node == nil || node.GetNode() == nil {
		return "EMPTY"
	}
	name := fmt.Sprintf("%T", node.GetNode())
	if index := strings.LastIndexByte(name, '.'); index >= 0 {
		name = name[index+1:]
	}
	return strings.TrimPrefix(name, "Node_")
}

func convertRangeVar(sql string, relation *pgquery.RangeVar) RelationRef {
	start := int(relation.GetLocation())
	components, end := scanQualifiedIdentifiers(sql, start)
	result := RelationRef{Location: sourceLocation(sql, start, end)}
	switch len(components) {
	case 1:
		result.Name = components[0]
	case 2:
		result.Schema = components[0]
		result.Name = components[1]
	default:
		if len(components) >= 3 {
			result.Catalog = components[len(components)-3]
			result.Schema = components[len(components)-2]
			result.Name = components[len(components)-1]
		}
	}
	applyIdentifierValue(&result.Catalog, relation.GetCatalogname())
	applyIdentifierValue(&result.Schema, relation.GetSchemaname())
	applyIdentifierValue(&result.Name, relation.GetRelname())
	if alias := relation.GetAlias(); alias != nil {
		result.Alias = scanAlias(sql, end, alias.GetAliasname())
		result.HasColumnAliases = len(alias.GetColnames()) > 0
	}
	return result
}

func applyIdentifierValue(identifier *Identifier, value string) {
	if value == "" {
		return
	}
	identifier.Value = value
	if identifier.Original == "" {
		identifier.Original = value
	}
}

func scanQualifiedIdentifiers(sql string, start int) ([]Identifier, int) {
	position := start
	result := make([]Identifier, 0, 3)
	for len(result) < 3 {
		identifier, end := scanIdentifier(sql, position)
		if identifier.Value == "" {
			break
		}
		result = append(result, identifier)
		position = end
		if position >= len(sql) || sql[position] != '.' {
			break
		}
		position++
	}
	return result, position
}

func scanIdentifier(sql string, start int) (Identifier, int) {
	start = skipSpace(sql, start)
	if start < 0 || start >= len(sql) {
		return Identifier{}, start
	}
	if sql[start] == '"' {
		position := start + 1
		var value strings.Builder
		for position < len(sql) {
			if sql[position] != '"' {
				value.WriteByte(sql[position])
				position++
				continue
			}
			if position+1 < len(sql) && sql[position+1] == '"' {
				value.WriteByte('"')
				position += 2
				continue
			}
			position++
			return Identifier{Value: value.String(), Original: sql[start:position], Quoted: true}, position
		}
		return Identifier{}, start
	}
	position := start
	for position < len(sql) {
		r, size := utf8.DecodeRuneInString(sql[position:])
		if !(r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			break
		}
		position += size
	}
	if position == start {
		return Identifier{}, start
	}
	original := sql[start:position]
	return Identifier{Value: strings.ToLower(original), Original: original}, position
}

func scanAlias(sql string, start int, normalized string) Identifier {
	position := skipSpace(sql, start)
	word, end := scanIdentifier(sql, position)
	if strings.EqualFold(word.Value, "as") && !word.Quoted {
		position = skipSpace(sql, end)
		word, _ = scanIdentifier(sql, position)
	}
	applyIdentifierValue(&word, normalized)
	return word
}

func skipDot(sql string, position int) int {
	position = skipSpace(sql, position)
	if position < len(sql) && sql[position] == '.' {
		position++
	}
	return skipSpace(sql, position)
}

func skipSpace(sql string, position int) int {
	if position < 0 {
		return 0
	}
	for position < len(sql) {
		r, size := utf8.DecodeRuneInString(sql[position:])
		if !unicode.IsSpace(r) {
			break
		}
		position += size
	}
	return position
}

func findStar(sql string, start int) int {
	if start < 0 {
		start = 0
	}
	if start > len(sql) {
		return len(sql)
	}
	if offset := strings.IndexByte(sql[start:], '*'); offset >= 0 {
		return start + offset
	}
	return start
}

func sourceLocation(sql string, start, end int) Location {
	start = boundedEnd(sql, start)
	end = boundedEnd(sql, end)
	if end < start {
		end = start
	}
	line := 1
	column := 1
	for position := 0; position < start; {
		r, size := utf8.DecodeRuneInString(sql[position:])
		if r == '\n' {
			line++
			column = 1
		} else {
			column++
		}
		position += size
	}
	return Location{StartOffset: start, EndOffset: end, Line: line, Column: column}
}

func statementEnd(sql string, raw *pgquery.RawStmt) int {
	start := int(raw.GetStmtLocation())
	if raw.GetStmtLen() <= 0 {
		return len(sql)
	}
	return boundedEnd(sql, start+int(raw.GetStmtLen()))
}

func boundedEnd(sql string, position int) int {
	if position < 0 {
		return 0
	}
	if position > len(sql) {
		return len(sql)
	}
	return position
}

func relationKey(relation RelationRef) string {
	return fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%s", relation.QueryBlockID, relation.Catalog.Value, relation.Schema.Value, relation.Name.Value, relation.Alias.Value)
}

func dedupeRelations(relations []RelationRef) []RelationRef {
	write := 0
	last := ""
	for _, relation := range relations {
		key := fmt.Sprintf("%d\x00%s", relation.Location.StartOffset, relationKey(relation))
		if write > 0 && key == last {
			continue
		}
		relations[write] = relation
		write++
		last = key
	}
	return relations[:write]
}
