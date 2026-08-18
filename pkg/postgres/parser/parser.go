// Package parser implements the PostgreSQL parser adapter.
package parser

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	sqlfacts "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/facts"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// ParseOneStmt parses exactly one PostgreSQL statement.
func ParseOneStmt(sql string) (*pg_query.ParseResult, error) {
	tree, err := pg_query.Parse(sql)
	if err != nil {
		return nil, fmt.Errorf("parse postgresql sql: %w", err)
	}
	if len(tree.GetStmts()) == 0 {
		return nil, errors.New("parse postgresql sql: no statement found")
	}
	if len(tree.GetStmts()) > 1 {
		return nil, fmt.Errorf("parse postgresql sql: expected one statement, got %d", len(tree.GetStmts()))
	}
	return tree, nil
}

// ExtractFacts parses SQL and extracts dialect-neutral facts for static rules.
func ExtractFacts(sql string) (*sqlfacts.StatementFacts, error) {
	tree, err := ParseOneStmt(sql)
	if err != nil {
		return nil, err
	}

	stmt := tree.GetStmts()[0].GetStmt()
	if stmt == nil {
		return nil, errors.New("parse postgresql sql: empty statement")
	}

	facts := &sqlfacts.StatementFacts{}
	extractStatement(stmt, facts, true)
	populateCTEReferenceCounts(stmt, facts)
	facts.FunctionCalls = collectFunctionCalls(stmt)
	facts.StringLiterals = collectStringLiterals(stmt)
	facts.Subqueries = collectSubqueryFacts(stmt)
	return facts, nil
}

func extractStatement(node *pg_query.Node, facts *sqlfacts.StatementFacts, setKind bool) {
	if node == nil || facts == nil {
		return
	}

	switch stmt := node.Node.(type) {
	case *pg_query.Node_SelectStmt:
		extractSelect(stmt.SelectStmt, facts, setKind)
	case *pg_query.Node_InsertStmt:
		if setKind {
			facts.Kind = sqlfacts.StmtInsert
		}
		extractWithClause(stmt.InsertStmt.GetWithClause(), facts)
		table := tableRefFromRangeVar(stmt.InsertStmt.GetRelation())
		addTableRef(table, facts)
		targetColumns := targetColumnsFromNodes(stmt.InsertStmt.GetCols(), table)
		defaultValues := len(targetColumns) == 0 && stmt.InsertStmt.GetSelectStmt() == nil
		facts.Insert = &sqlfacts.InsertFact{
			Table:            table,
			TargetColumns:    targetColumns,
			HasTargetColumns: len(targetColumns) > 0,
			DefaultValues:    defaultValues,
		}
		facts.Mutations = append(facts.Mutations, sqlfacts.MutationFact{
			Kind:               sqlfacts.MutationInsert,
			Table:              table,
			Columns:            targetColumns,
			ImplicitAllColumns: len(targetColumns) == 0 && !defaultValues,
			DefaultValues:      defaultValues,
		})
		extractStatement(stmt.InsertStmt.GetSelectStmt(), facts, false)
	case *pg_query.Node_UpdateStmt:
		if setKind {
			facts.Kind = sqlfacts.StmtUpdate
		}
		extractWithClause(stmt.UpdateStmt.GetWithClause(), facts)
		table := tableRefFromRangeVar(stmt.UpdateStmt.GetRelation())
		addTableRef(table, facts)
		facts.Mutations = append(facts.Mutations, sqlfacts.MutationFact{
			Kind:    sqlfacts.MutationUpdate,
			Table:   table,
			Columns: targetColumnsFromNodes(stmt.UpdateStmt.GetTargetList(), table),
		})
		for _, from := range stmt.UpdateStmt.GetFromClause() {
			extractFromNode(from, facts)
		}
		extractWhere(stmt.UpdateStmt.GetWhereClause(), facts)
	case *pg_query.Node_DeleteStmt:
		if setKind {
			facts.Kind = sqlfacts.StmtDelete
		}
		extractWithClause(stmt.DeleteStmt.GetWithClause(), facts)
		addRangeVar(stmt.DeleteStmt.GetRelation(), facts)
		for _, using := range stmt.DeleteStmt.GetUsingClause() {
			extractFromNode(using, facts)
		}
		extractWhere(stmt.DeleteStmt.GetWhereClause(), facts)
	default:
		if setKind {
			facts.Kind = sqlfacts.StmtUnknown
		}
	}
}

func extractSelect(stmt *pg_query.SelectStmt, facts *sqlfacts.StatementFacts, setKind bool) {
	if stmt == nil || facts == nil {
		return
	}
	if setKind {
		facts.Kind = sqlfacts.StmtSelect
		facts.TopLevelWhereKnown = true
		facts.TopLevelHasWhere = stmt.GetWhereClause() != nil
	}

	extractWithClause(stmt.GetWithClause(), facts)

	for _, from := range stmt.GetFromClause() {
		extractFromNode(from, facts)
	}
	for _, targetNode := range stmt.GetTargetList() {
		target := targetNode.GetResTarget()
		if target == nil {
			continue
		}
		if star, ok := selectStar(target.GetVal()); ok {
			facts.SelectStars = append(facts.SelectStars, star)
		}
		facts.SelectCols = append(facts.SelectCols, collectColumnRefs(target.GetVal())...)
	}

	extractWhere(stmt.GetWhereClause(), facts)

	for _, sortNode := range stmt.GetSortClause() {
		sortBy := sortNode.GetSortBy()
		if sortBy == nil {
			continue
		}
		item := sortGroupItemFromNode(sortBy.GetNode(), facts)
		facts.OrderByItems = append(facts.OrderByItems, item)
		if item.Kind == sqlfacts.ExprColumn && item.Column.Name != "" {
			facts.OrderBy = append(facts.OrderBy, item.Column)
			continue
		}
		if col, ok := columnRefFromNode(sortBy.GetNode()); ok {
			facts.OrderBy = append(facts.OrderBy, col)
		}
	}
	for _, groupNode := range stmt.GetGroupClause() {
		item := sortGroupItemFromNode(groupNode, facts)
		facts.GroupByItems = append(facts.GroupByItems, item)
		if item.Kind == sqlfacts.ExprColumn && item.Column.Name != "" {
			facts.GroupBy = append(facts.GroupBy, item.Column)
			continue
		}
		if col, ok := columnRefFromNode(groupNode); ok {
			facts.GroupBy = append(facts.GroupBy, col)
		}
	}
	for _, lockNode := range stmt.GetLockingClause() {
		if lock := lockFactFromNode(lockNode); lock.Strength != sqlfacts.LockUnknown {
			facts.Locks = append(facts.Locks, lock)
		}
	}

	limit := sqlfacts.LimitFact{}
	if value, ok := int64FromNode(stmt.GetLimitCount()); ok {
		limit.Limit = value
		limit.HasLimit = true
	}
	if value, ok := int64FromNode(stmt.GetLimitOffset()); ok {
		limit.Offset = value
		limit.HasOffset = true
	}
	if limit.HasLimit || limit.HasOffset {
		facts.Limit = &limit
	}

	if stmt.GetLarg() != nil {
		extractSelect(stmt.GetLarg(), facts, false)
	}
	if stmt.GetRarg() != nil {
		extractSelect(stmt.GetRarg(), facts, false)
	}
}

func extractWithClause(with *pg_query.WithClause, facts *sqlfacts.StatementFacts) {
	if with == nil || facts == nil {
		return
	}
	for _, cteNode := range with.GetCtes() {
		cte := cteNode.GetCommonTableExpr()
		if cte == nil {
			continue
		}
		facts.CTEs = append(facts.CTEs, sqlfacts.CTEFact{
			Name:                   cte.GetCtename(),
			Recursive:              with.GetRecursive() || cte.GetCterecursive(),
			Materialized:           cte.GetCtematerialized() == pg_query.CTEMaterialize_CTEMaterializeAlways,
			NotMaterialized:        cte.GetCtematerialized() == pg_query.CTEMaterialize_CTEMaterializeNever,
			HasLimit:               selectTreeHasLimit(cte.GetCtequery()),
			HasRecursiveTerminator: recursiveCTEHasTerminator(cte),
		})
		extractStatement(cte.GetCtequery(), facts, false)
	}
}

func populateCTEReferenceCounts(root *pg_query.Node, facts *sqlfacts.StatementFacts) {
	if root == nil || facts == nil || len(facts.CTEs) == 0 {
		return
	}
	names := make(map[string]bool, len(facts.CTEs))
	for _, cte := range facts.CTEs {
		if cte.Name != "" {
			names[strings.ToLower(cte.Name)] = true
		}
	}
	if len(names) == 0 {
		return
	}
	counts := make(map[string]int, len(names))
	countCTEReferences(root, names, counts)
	for i := range facts.CTEs {
		facts.CTEs[i].ReferenceCount = counts[strings.ToLower(facts.CTEs[i].Name)]
	}
}

func countCTEReferences(node *pg_query.Node, names map[string]bool, counts map[string]int) {
	if node == nil || len(names) == 0 {
		return
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_RangeVar:
		if name := strings.ToLower(n.RangeVar.GetRelname()); names[name] {
			counts[name]++
		}
	case *pg_query.Node_SelectStmt:
		countCTEReferencesInSelect(n.SelectStmt, names, counts)
	case *pg_query.Node_InsertStmt:
		countCTEReferences(n.InsertStmt.GetSelectStmt(), names, counts)
	case *pg_query.Node_UpdateStmt:
		for _, from := range n.UpdateStmt.GetFromClause() {
			countCTEReferences(from, names, counts)
		}
		countCTEReferences(n.UpdateStmt.GetWhereClause(), names, counts)
	case *pg_query.Node_DeleteStmt:
		for _, using := range n.DeleteStmt.GetUsingClause() {
			countCTEReferences(using, names, counts)
		}
		countCTEReferences(n.DeleteStmt.GetWhereClause(), names, counts)
	case *pg_query.Node_JoinExpr:
		countCTEReferences(n.JoinExpr.GetLarg(), names, counts)
		countCTEReferences(n.JoinExpr.GetRarg(), names, counts)
		countCTEReferences(n.JoinExpr.GetQuals(), names, counts)
	case *pg_query.Node_RangeSubselect:
		countCTEReferences(n.RangeSubselect.GetSubquery(), names, counts)
	case *pg_query.Node_AExpr:
		countCTEReferences(n.AExpr.GetLexpr(), names, counts)
		countCTEReferences(n.AExpr.GetRexpr(), names, counts)
	case *pg_query.Node_BoolExpr:
		for _, arg := range n.BoolExpr.GetArgs() {
			countCTEReferences(arg, names, counts)
		}
	case *pg_query.Node_ResTarget:
		countCTEReferences(n.ResTarget.GetVal(), names, counts)
	case *pg_query.Node_SortBy:
		countCTEReferences(n.SortBy.GetNode(), names, counts)
	case *pg_query.Node_TypeCast:
		countCTEReferences(n.TypeCast.GetArg(), names, counts)
	case *pg_query.Node_CollateClause:
		countCTEReferences(n.CollateClause.GetArg(), names, counts)
	case *pg_query.Node_FuncCall:
		for _, arg := range n.FuncCall.GetArgs() {
			countCTEReferences(arg, names, counts)
		}
	case *pg_query.Node_SubLink:
		countCTEReferences(n.SubLink.GetSubselect(), names, counts)
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			countCTEReferences(item, names, counts)
		}
	}
}

func countCTEReferencesInSelect(stmt *pg_query.SelectStmt, names map[string]bool, counts map[string]int) {
	if stmt == nil {
		return
	}
	for _, from := range stmt.GetFromClause() {
		countCTEReferences(from, names, counts)
	}
	for _, target := range stmt.GetTargetList() {
		countCTEReferences(target, names, counts)
	}
	countCTEReferences(stmt.GetWhereClause(), names, counts)
	for _, group := range stmt.GetGroupClause() {
		countCTEReferences(group, names, counts)
	}
	for _, sort := range stmt.GetSortClause() {
		countCTEReferences(sort, names, counts)
	}
	countCTEReferences(stmt.GetLimitCount(), names, counts)
	countCTEReferences(stmt.GetLimitOffset(), names, counts)
	if stmt.GetLarg() != nil {
		countCTEReferencesInSelect(stmt.GetLarg(), names, counts)
	}
	if stmt.GetRarg() != nil {
		countCTEReferencesInSelect(stmt.GetRarg(), names, counts)
	}
}

func selectTreeHasLimit(node *pg_query.Node) bool {
	if node == nil {
		return false
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_SelectStmt:
		return selectStmtHasLimit(n.SelectStmt)
	case *pg_query.Node_InsertStmt:
		return selectTreeHasLimit(n.InsertStmt.GetSelectStmt())
	default:
		return false
	}
}

func selectStmtHasLimit(stmt *pg_query.SelectStmt) bool {
	if stmt == nil {
		return false
	}
	if stmt.GetLimitCount() != nil {
		return true
	}
	if selectStmtHasLimit(stmt.GetLarg()) || selectStmtHasLimit(stmt.GetRarg()) {
		return true
	}
	for _, from := range stmt.GetFromClause() {
		if sub := from.GetRangeSubselect(); sub != nil && selectTreeHasLimit(sub.GetSubquery()) {
			return true
		}
	}
	return false
}

func recursiveCTEHasTerminator(cte *pg_query.CommonTableExpr) bool {
	if cte == nil || cte.GetCtename() == "" {
		return false
	}
	return recursiveSelectHasTerminator(cte.GetCtequery(), strings.ToLower(cte.GetCtename()))
}

func recursiveSelectHasTerminator(node *pg_query.Node, cteName string) bool {
	if node == nil || cteName == "" {
		return false
	}
	stmt := node.GetSelectStmt()
	if stmt == nil {
		return false
	}
	if selectStmtReferencesCTE(stmt, cteName) && stmt.GetWhereClause() != nil {
		return true
	}
	if recursiveSelectStmtHasTerminator(stmt.GetLarg(), cteName) || recursiveSelectStmtHasTerminator(stmt.GetRarg(), cteName) {
		return true
	}
	for _, from := range stmt.GetFromClause() {
		if sub := from.GetRangeSubselect(); sub != nil && recursiveSelectHasTerminator(sub.GetSubquery(), cteName) {
			return true
		}
	}
	return false
}

func recursiveSelectStmtHasTerminator(stmt *pg_query.SelectStmt, cteName string) bool {
	if stmt == nil {
		return false
	}
	return recursiveSelectHasTerminator(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: stmt}}, cteName)
}

func selectStmtReferencesCTE(stmt *pg_query.SelectStmt, cteName string) bool {
	if stmt == nil || cteName == "" {
		return false
	}
	counts := map[string]int{}
	countCTEReferencesInSelect(stmt, map[string]bool{cteName: true}, counts)
	return counts[cteName] > 0
}

func extractWhere(node *pg_query.Node, facts *sqlfacts.StatementFacts) {
	if node == nil || facts == nil {
		return
	}
	facts.HasWhere = true
	facts.WhereCols = append(facts.WhereCols, collectColumnRefs(node)...)
	facts.InPredicates = append(facts.InPredicates, collectInPredicates(node)...)
	facts.LikePredicates = append(facts.LikePredicates, collectLikePredicates(node)...)
	facts.NullComparisons = append(facts.NullComparisons, collectNullComparisons(node)...)
	facts.OrPredicates = append(facts.OrPredicates, collectOrPredicates(node, facts)...)
	facts.ColumnOps = append(facts.ColumnOps, collectColumnOps(node)...)
	facts.NegativePredicates = append(facts.NegativePredicates, collectNegativePredicates(node)...)
	facts.Comparisons = append(facts.Comparisons, collectComparisons(node)...)
}

func extractFromNode(node *pg_query.Node, facts *sqlfacts.StatementFacts) {
	if node == nil || facts == nil {
		return
	}

	switch n := node.Node.(type) {
	case *pg_query.Node_RangeVar:
		addRangeVar(n.RangeVar, facts)
	case *pg_query.Node_JoinExpr:
		extractJoin(n.JoinExpr, facts)
	case *pg_query.Node_RangeSubselect:
		if alias := n.RangeSubselect.GetAlias(); alias != nil {
			facts.Tables = append(facts.Tables, sqlfacts.TableRef{Name: alias.GetAliasname()})
		}
		extractStatement(n.RangeSubselect.GetSubquery(), facts, false)
	}
}

func collectSubqueryFacts(root *pg_query.Node) []sqlfacts.SubqueryFact {
	var out []sqlfacts.SubqueryFact
	collectSubqueryFactsInNode(root, sqlfacts.SubqueryLocationOther, 0, &out)
	return out
}

func collectSubqueryFactsInNode(node *pg_query.Node, location sqlfacts.SubqueryLocation, depth int, out *[]sqlfacts.SubqueryFact) {
	if node == nil || out == nil {
		return
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_SelectStmt:
		stmt := n.SelectStmt
		if stmt == nil {
			return
		}
		extractWithSubqueries(stmt.GetWithClause(), depth, out)
		for _, target := range stmt.GetTargetList() {
			collectSubqueryFactsInNode(target, sqlfacts.SubqueryLocationSelect, depth, out)
		}
		collectSubqueryFactsInNode(stmt.GetWhereClause(), sqlfacts.SubqueryLocationWhere, depth, out)
		for _, from := range stmt.GetFromClause() {
			collectSubqueryFactsInNode(from, sqlfacts.SubqueryLocationFrom, depth, out)
		}
		for _, group := range stmt.GetGroupClause() {
			collectSubqueryFactsInNode(group, sqlfacts.SubqueryLocationOther, depth, out)
		}
		for _, sort := range stmt.GetSortClause() {
			collectSubqueryFactsInNode(sort, sqlfacts.SubqueryLocationOther, depth, out)
		}
		collectSubqueryFactsInNode(stmt.GetHavingClause(), sqlfacts.SubqueryLocationWhere, depth, out)
		if stmt.GetLarg() != nil {
			collectSubqueryFactsInSelect(stmt.GetLarg(), location, depth, out)
		}
		if stmt.GetRarg() != nil {
			collectSubqueryFactsInSelect(stmt.GetRarg(), location, depth, out)
		}
	case *pg_query.Node_InsertStmt:
		extractWithSubqueries(n.InsertStmt.GetWithClause(), depth, out)
		collectSubqueryFactsInNode(n.InsertStmt.GetSelectStmt(), location, depth, out)
	case *pg_query.Node_UpdateStmt:
		extractWithSubqueries(n.UpdateStmt.GetWithClause(), depth, out)
		for _, from := range n.UpdateStmt.GetFromClause() {
			collectSubqueryFactsInNode(from, sqlfacts.SubqueryLocationFrom, depth, out)
		}
		collectSubqueryFactsInNode(n.UpdateStmt.GetWhereClause(), sqlfacts.SubqueryLocationWhere, depth, out)
	case *pg_query.Node_DeleteStmt:
		extractWithSubqueries(n.DeleteStmt.GetWithClause(), depth, out)
		for _, using := range n.DeleteStmt.GetUsingClause() {
			collectSubqueryFactsInNode(using, sqlfacts.SubqueryLocationFrom, depth, out)
		}
		collectSubqueryFactsInNode(n.DeleteStmt.GetWhereClause(), sqlfacts.SubqueryLocationWhere, depth, out)
	case *pg_query.Node_RangeSubselect:
		*out = append(*out, sqlfacts.SubqueryFact{
			Kind:             sqlfacts.SubqueryDerived,
			Location:         sqlfacts.SubqueryLocationFrom,
			Depth:            depth + 1,
			SubqueryHasWhere: selectNodeHasWhere(n.RangeSubselect.GetSubquery()),
		})
		collectSubqueryFactsInNode(n.RangeSubselect.GetSubquery(), sqlfacts.SubqueryLocationFrom, depth+1, out)
	case *pg_query.Node_SubLink:
		subLink := n.SubLink
		fact := subqueryFactFromSubLink(subLink, location, depth+1)
		*out = append(*out, fact)
		collectSubqueryFactsInNode(subLink.GetTestexpr(), location, depth, out)
		collectSubqueryFactsInNode(subLink.GetSubselect(), location, depth+1, out)
	case *pg_query.Node_AExpr:
		collectSubqueryFactsInNode(n.AExpr.GetLexpr(), location, depth, out)
		collectSubqueryFactsInNode(n.AExpr.GetRexpr(), location, depth, out)
	case *pg_query.Node_BoolExpr:
		if n.BoolExpr.GetBoolop() == pg_query.BoolExprType_NOT_EXPR {
			for _, arg := range n.BoolExpr.GetArgs() {
				if subLink := arg.GetSubLink(); subLink != nil {
					fact := subqueryFactFromSubLink(subLink, location, depth+1)
					fact.Negated = true
					*out = append(*out, fact)
					collectSubqueryFactsInNode(subLink.GetTestexpr(), location, depth, out)
					collectSubqueryFactsInNode(subLink.GetSubselect(), location, depth+1, out)
					continue
				}
				collectSubqueryFactsInNode(arg, location, depth, out)
			}
			return
		}
		for _, arg := range n.BoolExpr.GetArgs() {
			collectSubqueryFactsInNode(arg, location, depth, out)
		}
	case *pg_query.Node_JoinExpr:
		collectSubqueryFactsInNode(n.JoinExpr.GetLarg(), sqlfacts.SubqueryLocationFrom, depth, out)
		collectSubqueryFactsInNode(n.JoinExpr.GetRarg(), sqlfacts.SubqueryLocationFrom, depth, out)
		collectSubqueryFactsInNode(n.JoinExpr.GetQuals(), sqlfacts.SubqueryLocationWhere, depth, out)
	case *pg_query.Node_ResTarget:
		collectSubqueryFactsInNode(n.ResTarget.GetVal(), location, depth, out)
	case *pg_query.Node_SortBy:
		collectSubqueryFactsInNode(n.SortBy.GetNode(), location, depth, out)
	case *pg_query.Node_TypeCast:
		collectSubqueryFactsInNode(n.TypeCast.GetArg(), location, depth, out)
	case *pg_query.Node_CollateClause:
		collectSubqueryFactsInNode(n.CollateClause.GetArg(), location, depth, out)
	case *pg_query.Node_FuncCall:
		for _, arg := range n.FuncCall.GetArgs() {
			collectSubqueryFactsInNode(arg, location, depth, out)
		}
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			collectSubqueryFactsInNode(item, location, depth, out)
		}
	}
}

func collectSubqueryFactsInSelect(stmt *pg_query.SelectStmt, location sqlfacts.SubqueryLocation, depth int, out *[]sqlfacts.SubqueryFact) {
	if stmt == nil {
		return
	}
	collectSubqueryFactsInNode(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: stmt}}, location, depth, out)
}

func extractWithSubqueries(with *pg_query.WithClause, depth int, out *[]sqlfacts.SubqueryFact) {
	if with == nil || out == nil {
		return
	}
	for _, cteNode := range with.GetCtes() {
		cte := cteNode.GetCommonTableExpr()
		if cte != nil {
			collectSubqueryFactsInNode(cte.GetCtequery(), sqlfacts.SubqueryLocationOther, depth, out)
		}
	}
}

func subqueryFactFromSubLink(subLink *pg_query.SubLink, location sqlfacts.SubqueryLocation, depth int) sqlfacts.SubqueryFact {
	fact := sqlfacts.SubqueryFact{
		Kind:             subqueryKind(subLink),
		Location:         location,
		Depth:            depth,
		Negated:          subqueryNegated(subLink),
		SubqueryHasWhere: selectNodeHasWhere(subLink.GetSubselect()),
		OutputColumn:     firstSelectOutputColumn(subLink.GetSubselect()),
	}
	if fact.Location == sqlfacts.SubqueryLocationUnknown {
		fact.Location = sqlfacts.SubqueryLocationOther
	}
	if col, ok := columnRefFromNode(subLink.GetTestexpr()); ok {
		fact.TestColumn = col
	}
	return fact
}

func subqueryKind(subLink *pg_query.SubLink) sqlfacts.SubqueryKind {
	if subLink == nil {
		return sqlfacts.SubqueryUnknown
	}
	switch subLink.GetSubLinkType() {
	case pg_query.SubLinkType_EXISTS_SUBLINK:
		return sqlfacts.SubqueryExists
	case pg_query.SubLinkType_ANY_SUBLINK:
		if operatorName(subLink.GetOperName()) == "=" || operatorName(subLink.GetOperName()) == "<>" || len(subLink.GetOperName()) == 0 {
			return sqlfacts.SubqueryIn
		}
		return sqlfacts.SubqueryAny
	case pg_query.SubLinkType_ALL_SUBLINK:
		return sqlfacts.SubqueryAll
	case pg_query.SubLinkType_EXPR_SUBLINK, pg_query.SubLinkType_MULTIEXPR_SUBLINK:
		return sqlfacts.SubqueryScalar
	case pg_query.SubLinkType_ROWCOMPARE_SUBLINK:
		return sqlfacts.SubqueryRowCompare
	case pg_query.SubLinkType_ARRAY_SUBLINK:
		return sqlfacts.SubqueryArray
	default:
		return sqlfacts.SubqueryUnknown
	}
}

func subqueryNegated(subLink *pg_query.SubLink) bool {
	if subLink == nil {
		return false
	}
	op := operatorName(subLink.GetOperName())
	return op == "<>" || op == "!=" || subLink.GetSubLinkType() == pg_query.SubLinkType_ALL_SUBLINK
}

func firstSelectOutputColumn(node *pg_query.Node) sqlfacts.ColumnRef {
	stmt := selectStmtFromNode(node)
	if stmt == nil || len(stmt.GetTargetList()) == 0 {
		return sqlfacts.ColumnRef{}
	}
	target := stmt.GetTargetList()[0].GetResTarget()
	if target == nil {
		return sqlfacts.ColumnRef{}
	}
	col, ok := columnRefFromNode(target.GetVal())
	if !ok {
		return sqlfacts.ColumnRef{}
	}
	if col.Table != "" {
		return col
	}
	tables := tablesFromSelectFromClause(stmt)
	if len(tables) == 1 {
		col.Schema = tables[0].Schema
		col.Table = tables[0].EffectiveName()
	}
	return col
}

func selectStmtFromNode(node *pg_query.Node) *pg_query.SelectStmt {
	if node == nil {
		return nil
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_SelectStmt:
		return n.SelectStmt
	default:
		return nil
	}
}

func tablesFromSelectFromClause(stmt *pg_query.SelectStmt) []sqlfacts.TableRef {
	if stmt == nil {
		return nil
	}
	var tables []sqlfacts.TableRef
	for _, from := range stmt.GetFromClause() {
		collectTableRefsFromNode(from, &tables)
	}
	return tables
}

func collectTableRefsFromNode(node *pg_query.Node, out *[]sqlfacts.TableRef) {
	if node == nil || out == nil {
		return
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_RangeVar:
		ref := tableRefFromRangeVar(n.RangeVar)
		if ref.Name != "" || ref.Alias != "" {
			*out = append(*out, ref)
		}
	case *pg_query.Node_JoinExpr:
		collectTableRefsFromNode(n.JoinExpr.GetLarg(), out)
		collectTableRefsFromNode(n.JoinExpr.GetRarg(), out)
	}
}

func extractJoin(join *pg_query.JoinExpr, facts *sqlfacts.StatementFacts) {
	if join == nil || facts == nil {
		return
	}

	extractFromNode(join.GetLarg(), facts)
	extractFromNode(join.GetRarg(), facts)

	joinFact := sqlfacts.JoinFact{
		Type:       mapJoinType(join.GetJointype()),
		LeftTable:  relationName(join.GetLarg()),
		RightTable: relationName(join.GetRarg()),
		Natural:    join.GetIsNatural(),
		HasOn:      join.GetQuals() != nil,
		HasOnOpCol: joinHasColumnOperation(join.GetQuals()),
	}
	joinFact.Columns = collectJoinColumnPairs(join.GetQuals())
	for _, usingNode := range join.GetUsingClause() {
		if name := stringFromNode(usingNode); name != "" {
			joinFact.UsingCols = append(joinFact.UsingCols, sqlfacts.ColumnRef{Name: name})
		}
	}

	facts.Joins = append(facts.Joins, joinFact)
}

func addRangeVar(rv *pg_query.RangeVar, facts *sqlfacts.StatementFacts) {
	addTableRef(tableRefFromRangeVar(rv), facts)
}

func tableRefFromRangeVar(rv *pg_query.RangeVar) sqlfacts.TableRef {
	if rv == nil {
		return sqlfacts.TableRef{}
	}
	ref := sqlfacts.TableRef{
		Schema: rv.GetSchemaname(),
		Name:   rv.GetRelname(),
	}
	if alias := rv.GetAlias(); alias != nil {
		ref.Alias = alias.GetAliasname()
	}
	return ref
}

func addTableRef(ref sqlfacts.TableRef, facts *sqlfacts.StatementFacts) {
	if facts == nil || ref.Name == "" && ref.Alias == "" {
		return
	}
	facts.Tables = append(facts.Tables, ref)
}

func targetColumnsFromNodes(nodes []*pg_query.Node, table sqlfacts.TableRef) []sqlfacts.ColumnRef {
	columns := make([]sqlfacts.ColumnRef, 0, len(nodes))
	for _, node := range nodes {
		if name := targetColumnName(node); name != "" {
			columns = append(columns, sqlfacts.ColumnRef{
				Schema: table.Schema,
				Table:  table.EffectiveName(),
				Name:   name,
			})
		}
	}
	return columns
}

func targetColumnName(node *pg_query.Node) string {
	if node == nil {
		return ""
	}
	if target := node.GetResTarget(); target != nil {
		if target.GetName() != "" {
			return target.GetName()
		}
		if col, ok := columnRefFromNode(target.GetVal()); ok {
			return col.Name
		}
	}
	return ""
}

func lockFactFromNode(node *pg_query.Node) sqlfacts.LockFact {
	if node == nil {
		return sqlfacts.LockFact{}
	}
	clause := node.GetLockingClause()
	if clause == nil {
		return sqlfacts.LockFact{}
	}
	lock := sqlfacts.LockFact{Strength: lockStrength(clause.GetStrength())}
	for _, relNode := range clause.GetLockedRels() {
		if name := stringFromNode(relNode); name != "" {
			lock.Tables = append(lock.Tables, name)
			continue
		}
		if col, ok := columnRefParts(relNode); ok && len(col) > 0 {
			lock.Tables = append(lock.Tables, col[len(col)-1])
		}
	}
	return lock
}

func lockStrength(strength pg_query.LockClauseStrength) sqlfacts.LockStrength {
	switch strength {
	case pg_query.LockClauseStrength_LCS_FORUPDATE:
		return sqlfacts.LockForUpdate
	case pg_query.LockClauseStrength_LCS_FORNOKEYUPDATE:
		return sqlfacts.LockForNoKeyUpdate
	case pg_query.LockClauseStrength_LCS_FORSHARE:
		return sqlfacts.LockForShare
	case pg_query.LockClauseStrength_LCS_FORKEYSHARE:
		return sqlfacts.LockForKeyShare
	default:
		return sqlfacts.LockUnknown
	}
}

func mapJoinType(t pg_query.JoinType) sqlfacts.JoinType {
	switch t {
	case pg_query.JoinType_JOIN_INNER:
		return sqlfacts.JoinInner
	case pg_query.JoinType_JOIN_LEFT:
		return sqlfacts.JoinLeft
	case pg_query.JoinType_JOIN_RIGHT:
		return sqlfacts.JoinRight
	case pg_query.JoinType_JOIN_FULL:
		return sqlfacts.JoinFull
	default:
		return sqlfacts.JoinUnknown
	}
}

func relationName(node *pg_query.Node) string {
	if node == nil {
		return ""
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_RangeVar:
		ref := sqlfacts.TableRef{
			Name:  n.RangeVar.GetRelname(),
			Alias: "",
		}
		if alias := n.RangeVar.GetAlias(); alias != nil {
			ref.Alias = alias.GetAliasname()
		}
		return ref.EffectiveName()
	case *pg_query.Node_JoinExpr:
		if alias := n.JoinExpr.GetAlias(); alias != nil {
			return alias.GetAliasname()
		}
		if right := relationName(n.JoinExpr.GetRarg()); right != "" {
			return right
		}
		return relationName(n.JoinExpr.GetLarg())
	case *pg_query.Node_RangeSubselect:
		if alias := n.RangeSubselect.GetAlias(); alias != nil {
			return alias.GetAliasname()
		}
	}
	return ""
}

func selectStar(node *pg_query.Node) (sqlfacts.SelectStarRef, bool) {
	col, ok := columnRefParts(node)
	if !ok || len(col) == 0 || col[len(col)-1] != "*" {
		return sqlfacts.SelectStarRef{}, false
	}
	if len(col) >= 2 {
		return sqlfacts.SelectStarRef{Table: col[len(col)-2]}, true
	}
	return sqlfacts.SelectStarRef{}, true
}

func sortGroupItemFromNode(node *pg_query.Node, facts *sqlfacts.StatementFacts) sqlfacts.SortGroupItemFact {
	item := sqlfacts.SortGroupItemFact{
		Kind:   expressionKind(node),
		Tables: tableNamesFromColumns(collectColumnRefs(node), facts),
	}
	if col, ok := columnRefFromNode(node); ok {
		item.Column = qualifyColumnRef(col, facts)
		item.Kind = sqlfacts.ExprColumn
		item.Expression = columnRefName(item.Column)
		if item.Column.Table != "" {
			item.Tables = []string{item.Column.Table}
		}
		return item
	}
	if ordinal, ok := ordinalFromNode(node); ok {
		item.Kind = sqlfacts.ExprOrdinal
		item.Ordinal = ordinal
		item.Expression = strconv.Itoa(ordinal)
		return item
	}
	if item.Expression == "" {
		item.Expression = expressionSummary(node)
	}
	return item
}

func expressionKind(node *pg_query.Node) sqlfacts.ExpressionKind {
	if node == nil {
		return sqlfacts.ExprUnknown
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_ColumnRef:
		return sqlfacts.ExprColumn
	case *pg_query.Node_AConst:
		return sqlfacts.ExprConstant
	case *pg_query.Node_FuncCall:
		return sqlfacts.ExprFunction
	case *pg_query.Node_AExpr, *pg_query.Node_BoolExpr:
		return sqlfacts.ExprOperator
	case *pg_query.Node_TypeCast, *pg_query.Node_CollateClause:
		return sqlfacts.ExprCast
	case *pg_query.Node_SubLink:
		return sqlfacts.ExprSubquery
	case *pg_query.Node_SortBy:
		return expressionKind(n.SortBy.GetNode())
	default:
		return sqlfacts.ExprOther
	}
}

func ordinalFromNode(node *pg_query.Node) (int, bool) {
	value, ok := int64FromNode(node)
	if !ok || value <= 0 || value > int64(int(^uint(0)>>1)) {
		return 0, false
	}
	return int(value), true
}

func qualifyColumnRef(col sqlfacts.ColumnRef, facts *sqlfacts.StatementFacts) sqlfacts.ColumnRef {
	if col.Name == "" || col.Table != "" || facts == nil || len(facts.Tables) != 1 {
		return col
	}
	table := facts.Tables[0]
	col.Schema = table.Schema
	col.Table = table.EffectiveName()
	return col
}

func tableNamesFromColumns(cols []sqlfacts.ColumnRef, facts *sqlfacts.StatementFacts) []string {
	seen := make(map[string]bool, len(cols))
	tables := make([]string, 0, len(cols))
	for _, col := range cols {
		col = qualifyColumnRef(col, facts)
		if col.Table == "" || seen[col.Table] {
			continue
		}
		seen[col.Table] = true
		tables = append(tables, col.Table)
	}
	return tables
}

func expressionSummary(node *pg_query.Node) string {
	if node == nil {
		return ""
	}
	if col, ok := columnRefFromNode(node); ok {
		return columnRefName(col)
	}
	if value := stringFromNode(node); value != "" {
		return value
	}
	if value, ok := int64FromNode(node); ok {
		return strconv.FormatInt(value, 10)
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_FuncCall:
		parts := nameParts(n.FuncCall.GetFuncname())
		if len(parts) > 0 {
			return strings.Join(parts, ".") + "(...)"
		}
	case *pg_query.Node_AExpr:
		if op := operatorName(n.AExpr.GetName()); op != "" {
			return "operator " + op
		}
	case *pg_query.Node_TypeCast:
		return expressionSummary(n.TypeCast.GetArg())
	case *pg_query.Node_CollateClause:
		return expressionSummary(n.CollateClause.GetArg())
	}
	return string(expressionKind(node))
}

func columnRefName(column sqlfacts.ColumnRef) string {
	parts := make([]string, 0, 3)
	if column.Schema != "" {
		parts = append(parts, column.Schema)
	}
	if column.Table != "" {
		parts = append(parts, column.Table)
	}
	if column.Name != "" {
		parts = append(parts, column.Name)
	}
	return strings.Join(parts, ".")
}

func columnRefFromNode(node *pg_query.Node) (sqlfacts.ColumnRef, bool) {
	parts, ok := columnRefParts(node)
	if !ok || len(parts) == 0 || parts[len(parts)-1] == "*" {
		return sqlfacts.ColumnRef{}, false
	}
	col := sqlfacts.ColumnRef{Name: parts[len(parts)-1]}
	if len(parts) >= 2 {
		col.Table = parts[len(parts)-2]
	}
	if len(parts) >= 3 {
		col.Schema = parts[len(parts)-3]
	}
	return col, true
}

func columnRefParts(node *pg_query.Node) ([]string, bool) {
	if node == nil {
		return nil, false
	}
	col := node.GetColumnRef()
	if col == nil {
		return nil, false
	}

	parts := make([]string, 0, len(col.GetFields()))
	for _, field := range col.GetFields() {
		if field.GetAStar() != nil {
			parts = append(parts, "*")
			continue
		}
		if value := stringFromNode(field); value != "" {
			parts = append(parts, value)
		}
	}
	return parts, len(parts) > 0
}

func collectColumnRefs(node *pg_query.Node) []sqlfacts.ColumnRef {
	if node == nil {
		return nil
	}
	if col, ok := columnRefFromNode(node); ok {
		return []sqlfacts.ColumnRef{col}
	}

	var cols []sqlfacts.ColumnRef
	switch n := node.Node.(type) {
	case *pg_query.Node_AExpr:
		cols = append(cols, collectColumnRefs(n.AExpr.GetLexpr())...)
		cols = append(cols, collectColumnRefs(n.AExpr.GetRexpr())...)
	case *pg_query.Node_BoolExpr:
		for _, arg := range n.BoolExpr.GetArgs() {
			cols = append(cols, collectColumnRefs(arg)...)
		}
	case *pg_query.Node_ResTarget:
		cols = append(cols, collectColumnRefs(n.ResTarget.GetVal())...)
	case *pg_query.Node_SortBy:
		cols = append(cols, collectColumnRefs(n.SortBy.GetNode())...)
	case *pg_query.Node_TypeCast:
		cols = append(cols, collectColumnRefs(n.TypeCast.GetArg())...)
	case *pg_query.Node_CollateClause:
		cols = append(cols, collectColumnRefs(n.CollateClause.GetArg())...)
	case *pg_query.Node_FuncCall:
		for _, arg := range n.FuncCall.GetArgs() {
			cols = append(cols, collectColumnRefs(arg)...)
		}
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			cols = append(cols, collectColumnRefs(item)...)
		}
	}
	return cols
}

func collectJoinColumnPairs(node *pg_query.Node) []sqlfacts.JoinColumnPair {
	if node == nil {
		return nil
	}

	switch n := node.Node.(type) {
	case *pg_query.Node_AExpr:
		if n.AExpr.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP && operatorName(n.AExpr.GetName()) == "=" {
			left, leftOK := columnRefFromNode(n.AExpr.GetLexpr())
			right, rightOK := columnRefFromNode(n.AExpr.GetRexpr())
			if leftOK && rightOK {
				return []sqlfacts.JoinColumnPair{{Left: left, Right: right}}
			}
		}
	case *pg_query.Node_BoolExpr:
		var pairs []sqlfacts.JoinColumnPair
		for _, arg := range n.BoolExpr.GetArgs() {
			pairs = append(pairs, collectJoinColumnPairs(arg)...)
		}
		return pairs
	}
	return nil
}

func joinHasColumnOperation(node *pg_query.Node) bool {
	if node == nil {
		return false
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_FuncCall:
		return len(collectColumnRefs(node)) > 0
	case *pg_query.Node_TypeCast:
		return len(collectColumnRefs(n.TypeCast.GetArg())) > 0
	case *pg_query.Node_CollateClause:
		return len(collectColumnRefs(n.CollateClause.GetArg())) > 0
	case *pg_query.Node_AExpr:
		if n.AExpr.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP {
			op := operatorName(n.AExpr.GetName())
			if !isComparisonOperator(op) && len(collectColumnRefs(node)) > 0 {
				return true
			}
		}
		return joinHasColumnOperation(n.AExpr.GetLexpr()) || joinHasColumnOperation(n.AExpr.GetRexpr())
	case *pg_query.Node_BoolExpr:
		for _, arg := range n.BoolExpr.GetArgs() {
			if joinHasColumnOperation(arg) {
				return true
			}
		}
	}
	return false
}

func isComparisonOperator(op string) bool {
	switch strings.ToUpper(strings.TrimSpace(op)) {
	case "=", "<>", "!=", "<", "<=", ">", ">=", "IS", "IS NOT", "IS DISTINCT FROM", "IS NOT DISTINCT FROM":
		return true
	default:
		return false
	}
}

func collectInPredicates(node *pg_query.Node) []sqlfacts.InPredicateFact {
	if node == nil {
		return nil
	}

	var predicates []sqlfacts.InPredicateFact
	switch n := node.Node.(type) {
	case *pg_query.Node_AExpr:
		if n.AExpr.GetKind() == pg_query.A_Expr_Kind_AEXPR_IN {
			if col, ok := columnRefFromNode(n.AExpr.GetLexpr()); ok {
				predicates = append(predicates, sqlfacts.InPredicateFact{
					Column:     col,
					ValueCount: listLength(n.AExpr.GetRexpr()),
					Negated:    operatorName(n.AExpr.GetName()) == "<>",
				})
			}
		}
		predicates = append(predicates, collectInPredicates(n.AExpr.GetLexpr())...)
		predicates = append(predicates, collectInPredicates(n.AExpr.GetRexpr())...)
	case *pg_query.Node_SubLink:
		if n.SubLink.GetSubLinkType() == pg_query.SubLinkType_ANY_SUBLINK || n.SubLink.GetSubLinkType() == pg_query.SubLinkType_ALL_SUBLINK {
			if col, ok := columnRefFromNode(n.SubLink.GetTestexpr()); ok {
				predicates = append(predicates, sqlfacts.InPredicateFact{
					Column:           col,
					Negated:          n.SubLink.GetSubLinkType() == pg_query.SubLinkType_ALL_SUBLINK || operatorName(n.SubLink.GetOperName()) == "<>",
					Subquery:         true,
					SubqueryHasWhere: selectNodeHasWhere(n.SubLink.GetSubselect()),
				})
			}
		}
		predicates = append(predicates, collectInPredicates(n.SubLink.GetTestexpr())...)
		predicates = append(predicates, collectInPredicates(n.SubLink.GetSubselect())...)
	case *pg_query.Node_BoolExpr:
		for _, arg := range n.BoolExpr.GetArgs() {
			predicates = append(predicates, collectInPredicates(arg)...)
		}
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			predicates = append(predicates, collectInPredicates(item)...)
		}
	}
	return predicates
}

func collectLikePredicates(node *pg_query.Node) []sqlfacts.LikePredicateFact {
	if node == nil {
		return nil
	}
	var predicates []sqlfacts.LikePredicateFact
	switch n := node.Node.(type) {
	case *pg_query.Node_AExpr:
		kind := n.AExpr.GetKind()
		if kind == pg_query.A_Expr_Kind_AEXPR_LIKE || kind == pg_query.A_Expr_Kind_AEXPR_ILIKE {
			if col, ok := columnRefFromNode(n.AExpr.GetLexpr()); ok {
				pattern := stringFromNode(n.AExpr.GetRexpr())
				hasWildcard, leadingWildcard := likeWildcardInfo(pattern)
				predicates = append(predicates, sqlfacts.LikePredicateFact{
					Column:          col,
					Pattern:         pattern,
					CaseInsensitive: kind == pg_query.A_Expr_Kind_AEXPR_ILIKE,
					Negated:         isNegativeLikeOperator(operatorName(n.AExpr.GetName())),
					HasWildcard:     hasWildcard,
					LeadingWildcard: leadingWildcard,
				})
			}
		}
		predicates = append(predicates, collectLikePredicates(n.AExpr.GetLexpr())...)
		predicates = append(predicates, collectLikePredicates(n.AExpr.GetRexpr())...)
	case *pg_query.Node_BoolExpr:
		for _, arg := range n.BoolExpr.GetArgs() {
			predicates = append(predicates, collectLikePredicates(arg)...)
		}
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			predicates = append(predicates, collectLikePredicates(item)...)
		}
	case *pg_query.Node_SubLink:
		predicates = append(predicates, collectLikePredicates(n.SubLink.GetTestexpr())...)
		predicates = append(predicates, collectLikePredicates(n.SubLink.GetSubselect())...)
	}
	return predicates
}

func collectNullComparisons(node *pg_query.Node) []sqlfacts.NullComparisonFact {
	if node == nil {
		return nil
	}
	var comparisons []sqlfacts.NullComparisonFact
	switch n := node.Node.(type) {
	case *pg_query.Node_NullTest:
		if col, ok := columnRefFromNode(n.NullTest.GetArg()); ok {
			switch n.NullTest.GetNulltesttype() {
			case pg_query.NullTestType_IS_NULL:
				comparisons = append(comparisons, sqlfacts.NullComparisonFact{Column: col, Operator: "IS"})
			case pg_query.NullTestType_IS_NOT_NULL:
				comparisons = append(comparisons, sqlfacts.NullComparisonFact{Column: col, Operator: "IS NOT"})
			}
		}
		comparisons = append(comparisons, collectNullComparisons(n.NullTest.GetArg())...)
	case *pg_query.Node_AExpr:
		if n.AExpr.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP {
			op := operatorName(n.AExpr.GetName())
			if isNullCompareOperator(op) {
				if col, ok := columnRefFromNode(n.AExpr.GetLexpr()); ok && isNullNode(n.AExpr.GetRexpr()) {
					comparisons = append(comparisons, sqlfacts.NullComparisonFact{Column: col, Operator: op})
				} else if col, ok := columnRefFromNode(n.AExpr.GetRexpr()); ok && isNullNode(n.AExpr.GetLexpr()) {
					comparisons = append(comparisons, sqlfacts.NullComparisonFact{Column: col, Operator: op})
				}
			}
		}
		comparisons = append(comparisons, collectNullComparisons(n.AExpr.GetLexpr())...)
		comparisons = append(comparisons, collectNullComparisons(n.AExpr.GetRexpr())...)
	case *pg_query.Node_BoolExpr:
		for _, arg := range n.BoolExpr.GetArgs() {
			comparisons = append(comparisons, collectNullComparisons(arg)...)
		}
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			comparisons = append(comparisons, collectNullComparisons(item)...)
		}
	}
	return comparisons
}

func collectOrPredicates(node *pg_query.Node, facts *sqlfacts.StatementFacts) []sqlfacts.OrPredicateFact {
	if node == nil {
		return nil
	}
	var predicates []sqlfacts.OrPredicateFact
	switch n := node.Node.(type) {
	case *pg_query.Node_BoolExpr:
		args := n.BoolExpr.GetArgs()
		if n.BoolExpr.GetBoolop() == pg_query.BoolExprType_OR_EXPR {
			for i := 0; i+1 < len(args); i++ {
				leftTables := tableNamesFromColumns(collectColumnRefs(args[i]), facts)
				rightTables := tableNamesFromColumns(collectColumnRefs(args[i+1]), facts)
				predicates = append(predicates, sqlfacts.OrPredicateFact{
					LeftTables:  leftTables,
					RightTables: rightTables,
				})
			}
		}
		for _, arg := range args {
			predicates = append(predicates, collectOrPredicates(arg, facts)...)
		}
	case *pg_query.Node_AExpr:
		predicates = append(predicates, collectOrPredicates(n.AExpr.GetLexpr(), facts)...)
		predicates = append(predicates, collectOrPredicates(n.AExpr.GetRexpr(), facts)...)
	case *pg_query.Node_SubLink:
		predicates = append(predicates, collectOrPredicates(n.SubLink.GetTestexpr(), facts)...)
		predicates = append(predicates, collectOrPredicates(n.SubLink.GetSubselect(), facts)...)
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			predicates = append(predicates, collectOrPredicates(item, facts)...)
		}
	}
	return predicates
}

func collectColumnOps(node *pg_query.Node) []sqlfacts.ColumnOpFact {
	if node == nil {
		return nil
	}
	var ops []sqlfacts.ColumnOpFact
	appendOps := func(kind sqlfacts.ExpressionKind, operation string, cols []sqlfacts.ColumnRef) {
		for _, col := range cols {
			if col.Name == "" {
				continue
			}
			ops = append(ops, sqlfacts.ColumnOpFact{Column: col, Kind: kind, Operation: operation})
		}
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_FuncCall:
		appendOps(sqlfacts.ExprFunction, expressionSummary(node), collectColumnRefs(node))
		for _, arg := range n.FuncCall.GetArgs() {
			ops = append(ops, collectColumnOps(arg)...)
		}
	case *pg_query.Node_TypeCast:
		appendOps(sqlfacts.ExprCast, "cast", collectColumnRefs(n.TypeCast.GetArg()))
		ops = append(ops, collectColumnOps(n.TypeCast.GetArg())...)
	case *pg_query.Node_CollateClause:
		appendOps(sqlfacts.ExprCast, "collate", collectColumnRefs(n.CollateClause.GetArg()))
		ops = append(ops, collectColumnOps(n.CollateClause.GetArg())...)
	case *pg_query.Node_AExpr:
		if n.AExpr.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP {
			op := operatorName(n.AExpr.GetName())
			if !isComparisonOperator(op) {
				appendOps(sqlfacts.ExprOperator, op, collectColumnRefs(node))
			}
		}
		ops = append(ops, collectColumnOps(n.AExpr.GetLexpr())...)
		ops = append(ops, collectColumnOps(n.AExpr.GetRexpr())...)
	case *pg_query.Node_BoolExpr:
		for _, arg := range n.BoolExpr.GetArgs() {
			ops = append(ops, collectColumnOps(arg)...)
		}
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			ops = append(ops, collectColumnOps(item)...)
		}
	}
	return ops
}

func collectNegativePredicates(node *pg_query.Node) []sqlfacts.NegativePredicateFact {
	if node == nil {
		return nil
	}
	var predicates []sqlfacts.NegativePredicateFact
	appendColumn := func(col sqlfacts.ColumnRef, operator string) {
		if col.Name != "" {
			predicates = append(predicates, sqlfacts.NegativePredicateFact{Column: col, Operator: operator})
		}
	}
	switch n := node.Node.(type) {
	case *pg_query.Node_AExpr:
		switch n.AExpr.GetKind() {
		case pg_query.A_Expr_Kind_AEXPR_IN:
			if operatorName(n.AExpr.GetName()) == "<>" {
				if col, ok := columnRefFromNode(n.AExpr.GetLexpr()); ok {
					appendColumn(col, "NOT IN")
				}
			}
		case pg_query.A_Expr_Kind_AEXPR_LIKE, pg_query.A_Expr_Kind_AEXPR_ILIKE:
			if isNegativeLikeOperator(operatorName(n.AExpr.GetName())) {
				if col, ok := columnRefFromNode(n.AExpr.GetLexpr()); ok {
					operator := "NOT LIKE"
					if n.AExpr.GetKind() == pg_query.A_Expr_Kind_AEXPR_ILIKE {
						operator = "NOT ILIKE"
					}
					appendColumn(col, operator)
				}
			}
		case pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN, pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM:
			if col, ok := columnRefFromNode(n.AExpr.GetLexpr()); ok {
				appendColumn(col, "NOT BETWEEN")
			}
		}
		predicates = append(predicates, collectNegativePredicates(n.AExpr.GetLexpr())...)
		predicates = append(predicates, collectNegativePredicates(n.AExpr.GetRexpr())...)
	case *pg_query.Node_BoolExpr:
		if n.BoolExpr.GetBoolop() == pg_query.BoolExprType_NOT_EXPR {
			for _, arg := range n.BoolExpr.GetArgs() {
				for _, col := range collectColumnRefs(arg) {
					appendColumn(col, "NOT")
				}
			}
		}
		for _, arg := range n.BoolExpr.GetArgs() {
			predicates = append(predicates, collectNegativePredicates(arg)...)
		}
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			predicates = append(predicates, collectNegativePredicates(item)...)
		}
	}
	return predicates
}

func collectComparisons(node *pg_query.Node) []sqlfacts.ComparisonFact {
	if node == nil {
		return nil
	}
	var comparisons []sqlfacts.ComparisonFact
	switch n := node.Node.(type) {
	case *pg_query.Node_AExpr:
		if n.AExpr.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP {
			op := operatorName(n.AExpr.GetName())
			if isComparisonOperator(op) {
				if comparison, ok := comparisonFact(n.AExpr.GetLexpr(), op, n.AExpr.GetRexpr()); ok {
					comparisons = append(comparisons, comparison)
				} else if comparison, ok := comparisonFact(n.AExpr.GetRexpr(), op, n.AExpr.GetLexpr()); ok {
					comparisons = append(comparisons, comparison)
				}
			}
		}
		comparisons = append(comparisons, collectComparisons(n.AExpr.GetLexpr())...)
		comparisons = append(comparisons, collectComparisons(n.AExpr.GetRexpr())...)
	case *pg_query.Node_BoolExpr:
		for _, arg := range n.BoolExpr.GetArgs() {
			comparisons = append(comparisons, collectComparisons(arg)...)
		}
	case *pg_query.Node_List:
		for _, item := range n.List.GetItems() {
			comparisons = append(comparisons, collectComparisons(item)...)
		}
	}
	return comparisons
}

func comparisonFact(colNode *pg_query.Node, op string, valueNode *pg_query.Node) (sqlfacts.ComparisonFact, bool) {
	col, ok := columnRefFromNode(colNode)
	if !ok {
		return sqlfacts.ComparisonFact{}, false
	}
	kind, valueType, explicitCast, parameter := comparisonValue(valueNode)
	if kind == sqlfacts.ValueUnknown {
		return sqlfacts.ComparisonFact{}, false
	}
	return sqlfacts.ComparisonFact{
		Column:       col,
		Operator:     op,
		ValueKind:    kind,
		ValueType:    valueType,
		ExplicitCast: explicitCast,
		Parameter:    parameter,
	}, true
}

func comparisonValue(node *pg_query.Node) (sqlfacts.ValueKind, string, bool, bool) {
	if node == nil {
		return sqlfacts.ValueUnknown, "", false, false
	}
	if cast := node.GetTypeCast(); cast != nil {
		kind, _, _, parameter := comparisonValue(cast.GetArg())
		return kind, typeName(cast.GetTypeName()), true, parameter
	}
	if node.GetParamRef() != nil {
		return sqlfacts.ValueParameter, "", false, true
	}
	if c := node.GetAConst(); c != nil {
		switch {
		case c.GetSval() != nil:
			return sqlfacts.ValueString, "text", false, false
		case c.GetIval() != nil:
			return sqlfacts.ValueInteger, "integer", false, false
		case c.GetFval() != nil:
			return sqlfacts.ValueFloat, "numeric", false, false
		case c.GetBoolval() != nil:
			return sqlfacts.ValueBoolean, "boolean", false, false
		case c.GetIsnull():
			return sqlfacts.ValueNull, "null", false, false
		}
	}
	return sqlfacts.ValueOther, "", false, false
}

func typeName(typ *pg_query.TypeName) string {
	if typ == nil {
		return ""
	}
	parts := nameParts(typ.GetNames())
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ".")
}

func likeWildcardInfo(pattern string) (bool, bool) {
	escaped := false
	for i, r := range pattern {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if r == '%' || r == '_' {
			return true, i == 0
		}
	}
	return false, false
}

func isNegativeLikeOperator(op string) bool {
	op = strings.TrimSpace(op)
	return strings.HasPrefix(op, "!") || strings.EqualFold(op, "not like") || strings.EqualFold(op, "not ilike")
}

func isNullCompareOperator(op string) bool {
	switch strings.ToUpper(strings.TrimSpace(op)) {
	case "=", "<>", "!=":
		return true
	default:
		return false
	}
}

func isNullNode(node *pg_query.Node) bool {
	if node == nil {
		return false
	}
	c := node.GetAConst()
	return c != nil && c.GetIsnull()
}

func collectFunctionCalls(node *pg_query.Node) []sqlfacts.FunctionCallFact {
	var calls []sqlfacts.FunctionCallFact
	walkSQLNodes(node, func(current *pg_query.Node) {
		call := current.GetFuncCall()
		if call == nil {
			return
		}
		parts := nameParts(call.GetFuncname())
		if len(parts) == 0 {
			return
		}
		fact := sqlfacts.FunctionCallFact{Name: normalizeIdentifier(parts[len(parts)-1])}
		if len(parts) > 1 {
			schemaParts := make([]string, 0, len(parts)-1)
			for _, part := range parts[:len(parts)-1] {
				schemaParts = append(schemaParts, normalizeIdentifier(part))
			}
			fact.Schema = strings.Join(schemaParts, ".")
		}
		calls = append(calls, fact)
	})
	return calls
}

func collectStringLiterals(node *pg_query.Node) []sqlfacts.StringLiteralFact {
	var literals []sqlfacts.StringLiteralFact
	walkSQLNodes(node, func(current *pg_query.Node) {
		c := current.GetAConst()
		if c == nil || c.GetSval() == nil {
			return
		}
		literals = append(literals, sqlfacts.StringLiteralFact{Value: c.GetSval().GetSval()})
	})
	return literals
}

func walkSQLNodes(node *pg_query.Node, visit func(*pg_query.Node)) {
	if node == nil {
		return
	}
	if visit != nil {
		visit(node)
	}

	switch n := node.Node.(type) {
	case *pg_query.Node_SelectStmt:
		if n.SelectStmt == nil {
			return
		}
		walkWithClause(n.SelectStmt.GetWithClause(), visit)
		walkNodeList(n.SelectStmt.GetTargetList(), visit)
		walkNodeList(n.SelectStmt.GetFromClause(), visit)
		walkSQLNodes(n.SelectStmt.GetWhereClause(), visit)
		walkNodeList(n.SelectStmt.GetGroupClause(), visit)
		walkSQLNodes(n.SelectStmt.GetHavingClause(), visit)
		walkNodeList(n.SelectStmt.GetWindowClause(), visit)
		walkNodeList(n.SelectStmt.GetValuesLists(), visit)
		walkNodeList(n.SelectStmt.GetSortClause(), visit)
		walkSQLNodes(n.SelectStmt.GetLimitOffset(), visit)
		walkSQLNodes(n.SelectStmt.GetLimitCount(), visit)
		walkNodeList(n.SelectStmt.GetLockingClause(), visit)
		if left := n.SelectStmt.GetLarg(); left != nil {
			walkSQLNodes(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: left}}, visit)
		}
		if right := n.SelectStmt.GetRarg(); right != nil {
			walkSQLNodes(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: right}}, visit)
		}
	case *pg_query.Node_InsertStmt:
		walkWithClause(n.InsertStmt.GetWithClause(), visit)
		walkSQLNodes(n.InsertStmt.GetSelectStmt(), visit)
		walkNodeList(n.InsertStmt.GetReturningList(), visit)
	case *pg_query.Node_UpdateStmt:
		walkWithClause(n.UpdateStmt.GetWithClause(), visit)
		walkNodeList(n.UpdateStmt.GetTargetList(), visit)
		walkSQLNodes(n.UpdateStmt.GetWhereClause(), visit)
		walkNodeList(n.UpdateStmt.GetFromClause(), visit)
		walkNodeList(n.UpdateStmt.GetReturningList(), visit)
	case *pg_query.Node_DeleteStmt:
		walkWithClause(n.DeleteStmt.GetWithClause(), visit)
		walkNodeList(n.DeleteStmt.GetUsingClause(), visit)
		walkSQLNodes(n.DeleteStmt.GetWhereClause(), visit)
		walkNodeList(n.DeleteStmt.GetReturningList(), visit)
	case *pg_query.Node_RangeSubselect:
		walkSQLNodes(n.RangeSubselect.GetSubquery(), visit)
	case *pg_query.Node_JoinExpr:
		walkSQLNodes(n.JoinExpr.GetLarg(), visit)
		walkSQLNodes(n.JoinExpr.GetRarg(), visit)
		walkSQLNodes(n.JoinExpr.GetQuals(), visit)
	case *pg_query.Node_AExpr:
		walkSQLNodes(n.AExpr.GetLexpr(), visit)
		walkSQLNodes(n.AExpr.GetRexpr(), visit)
	case *pg_query.Node_BoolExpr:
		walkNodeList(n.BoolExpr.GetArgs(), visit)
	case *pg_query.Node_ResTarget:
		walkSQLNodes(n.ResTarget.GetVal(), visit)
		walkNodeList(n.ResTarget.GetIndirection(), visit)
	case *pg_query.Node_SortBy:
		walkSQLNodes(n.SortBy.GetNode(), visit)
	case *pg_query.Node_TypeCast:
		walkSQLNodes(n.TypeCast.GetArg(), visit)
	case *pg_query.Node_FuncCall:
		walkNodeList(n.FuncCall.GetArgs(), visit)
		walkNodeList(n.FuncCall.GetAggOrder(), visit)
		walkSQLNodes(n.FuncCall.GetAggFilter(), visit)
	case *pg_query.Node_SubLink:
		walkSQLNodes(n.SubLink.GetTestexpr(), visit)
		walkSQLNodes(n.SubLink.GetSubselect(), visit)
	case *pg_query.Node_List:
		walkNodeList(n.List.GetItems(), visit)
	}
}

func walkNodeList(nodes []*pg_query.Node, visit func(*pg_query.Node)) {
	for _, node := range nodes {
		walkSQLNodes(node, visit)
	}
}

func walkWithClause(with *pg_query.WithClause, visit func(*pg_query.Node)) {
	if with == nil {
		return
	}
	for _, cteNode := range with.GetCtes() {
		cte := cteNode.GetCommonTableExpr()
		if cte == nil {
			continue
		}
		walkSQLNodes(cte.GetCtequery(), visit)
	}
}

func selectNodeHasWhere(node *pg_query.Node) bool {
	stmt := node.GetSelectStmt()
	return stmt != nil && stmt.GetWhereClause() != nil
}

func nameParts(nodes []*pg_query.Node) []string {
	parts := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if part := stringFromNode(node); part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

func normalizeIdentifier(name string) string {
	return strings.ToLower(strings.Trim(name, `"`))
}

func operatorName(nodes []*pg_query.Node) string {
	if len(nodes) == 0 {
		return ""
	}
	return stringFromNode(nodes[len(nodes)-1])
}

func listLength(node *pg_query.Node) int {
	if node == nil {
		return 0
	}
	if list := node.GetList(); list != nil {
		return len(list.GetItems())
	}
	return 0
}

func int64FromNode(node *pg_query.Node) (int64, bool) {
	if node == nil {
		return 0, false
	}
	if c := node.GetAConst(); c != nil {
		if v := c.GetIval(); v != nil {
			return int64(v.GetIval()), true
		}
		if v := c.GetFval(); v != nil {
			i, err := strconv.ParseInt(v.GetFval(), 10, 64)
			return i, err == nil
		}
	}
	if v := node.GetInteger(); v != nil {
		return int64(v.GetIval()), true
	}
	return 0, false
}

func stringFromNode(node *pg_query.Node) string {
	if node == nil {
		return ""
	}
	if value := node.GetString_(); value != nil {
		return value.GetSval()
	}
	if value := node.GetAConst(); value != nil && value.GetSval() != nil {
		return value.GetSval().GetSval()
	}
	return ""
}
