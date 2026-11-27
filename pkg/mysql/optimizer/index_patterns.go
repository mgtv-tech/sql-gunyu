package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func candidateMaxColumns(config *OptimizationConfig) int {
	if config != nil && config.MaxIndexColumns > 0 {
		return config.MaxIndexColumns
	}
	return 10
}

// indexPatternForTable adapts already-bound column roles. Physical shape
// enumeration belongs to cost; this adapter never inspects predicate values.
func indexPatternForTable(rootVTable, pt *explain.VirtualTable, info *db.TableInfo,
	conjunct *explain.Conjunct, cc *classifiedColumns) cost.IndexPattern {
	pattern := cost.IndexPattern{}
	eligible := func(col string) bool {
		return indexColumnsExist(info, []string{col}) && !isUnsupportedIndexColumnType(getColumnDataType(info, col))
	}
	for _, c := range cc.eqCols {
		if eligible(c.name) {
			pattern.Equality = append(pattern.Equality, c.name)
		}
	}
	for _, c := range cc.inCols {
		if eligible(c.name) {
			pattern.In = append(pattern.In, c.name)
		}
	}
	if len(pattern.In) > 0 &&
		pt.CoveringIndexEligible && pt.Limit != nil && len(cc.sortCols) > 0 &&
		pt.WhereDNF != nil && !pt.WhereDNF.Overflow && len(pt.WhereDNF.Conjuncts) == 1 &&
		pt.BlockPushdown&(explain.VBlockDistinct|explain.VBlockGroupBy|explain.VBlockHaving|explain.VBlockAggregate|explain.VBlockWindow) == 0 &&
		len(pt.SelectSubs) == 0 && len(pt.WhereSubs) == 0 && len(cc.sortCols) == pt.OrderFields.Len() {
		for i, field := range pt.OrderFields.All() {
			column := cc.sortCols[i]
			if field.IsExpr || column.colType != cc.sortCols[0].colType || !eligible(column.name) {
				pattern.TopNOrder = nil
				break
			}
			pattern.TopNOrder = append(pattern.TopNOrder, column.name)
		}
	}
	for _, c := range cc.rangeCols {
		if eligible(c.name) {
			pattern.Range = append(pattern.Range, c.name)
		}
	}
	if pt.JoinLookupFields != nil {
		for _, f := range pt.JoinLookupFields.All() {
			if f.Column != nil && joinFieldBelongsToVirtualTable(pt, f.Column) && eligible(f.Name()) {
				pattern.Join = append(pattern.Join, f.Name())
			}
		}
	}
	inPositiveExists, existsCorrCols, existsLocalCols := correlatedExistsForwardRoles(rootVTable, pt, info, conjunct)
	if len(existsCorrCols) > 0 {
		pattern.CorrelatedProbeKey = append(pattern.CorrelatedProbeKey, existsCorrCols...)
	}
	pattern.CorrelatedLocal, pattern.CorrelatedKey = correlatedExistsDriverRoles(rootVTable, pt, info, conjunct)
	required := []string{}
	if pt.CoveringIndexEligible && !pt.HasWildcardProjection && pt.ProjectedColumns != nil {
		required = append(required, pt.ProjectedColumns.Items()...)
	}
	for _, cols := range [][]indexColumn{cc.eqCols, cc.inCols, cc.rangeCols, cc.sortCols, cc.groupCols} {
		for _, column := range cols {
			required = append(required, column.name)
		}
	}
	required = append(required, pattern.Join...)
	required = append(required, pattern.CorrelatedProbeKey...)
	// Avoid promoting sibling OR predicates into every branch's shape.
	// Complete covering is independently checked against AllColumns by cost.
	// Inside a positive EXISTS block, SELECT * does not project table columns,
	// so bound local predicate columns remain eligible covering payload.
	if pt.CoveringIndexEligible && (pt.WhereDNF == nil || len(pt.WhereDNF.Conjuncts) <= 1) {
		if !pt.HasWildcardProjection && pt.AllColumns != nil {
			required = append(required, pt.AllColumns.Items()...)
		} else if inPositiveExists && len(existsLocalCols) > 0 {
			required = append(required, existsLocalCols...)
		}
	}
	for _, col := range required {
		if !isPKColumn(pt, col) && eligible(col) {
			pattern.Required = append(pattern.Required, col)
		}
	}
	return pattern
}

// correlatedExistsForwardRoles extracts ancestor-bound equality columns and
// local predicate/residual columns for any physical relation inside a positive
// EXISTS subquery block (without aggregates, windows, or SELECT subqueries).
// Unlike reverse-driver roles, forward probe roles apply across MySQL versions
// and engines and never inspect SQL literal values.
func correlatedExistsForwardRoles(rootVTable, pt *explain.VirtualTable, info *db.TableInfo,
	conjunct *explain.Conjunct) (inExists bool, corrCols, localCols []string) {
	if info == nil || pt == nil || pt.GetTable() == nil || len(pt.SelectSubs) != 0 ||
		pt.BlockPushdown&(explain.VBlockGroupBy|explain.VBlockHaving|explain.VBlockAggregate|explain.VBlockWindow) != 0 ||
		pt.WhereDNF == nil || pt.WhereDNF.Overflow ||
		len(pt.WhereDNF.Conjuncts) != 1 || conjunct == nil {
		return false, nil, nil
	}
	var enclosingBlock *explain.VirtualTable
	var sameBlockSources, ancestorSources map[parser.ResultSetNode]bool
	inExists, enclosingBlock, sameBlockSources, ancestorSources = correlatedExistsBlockContext(rootVTable, pt)
	if !inExists {
		return false, nil, nil
	}
	eligible := func(col string) bool {
		return indexColumnsExist(info, []string{col}) && !isUnsupportedIndexColumnType(getColumnDataType(info, col))
	}
	corrSeen := make(map[string]bool)
	localSeen := make(map[string]bool)
	addCorr := func(col string) {
		if col != "" && !corrSeen[col] && info.GetColumn(col) != nil && eligible(col) {
			corrSeen[col] = true
			corrCols = append(corrCols, col)
		}
	}
	addLocal := func(col string) {
		if col != "" && !localSeen[col] && info.GetColumn(col) != nil && eligible(col) {
			localSeen[col] = true
			localCols = append(localCols, col)
		}
	}
	scanConjunct := func(c *explain.Conjunct, collectLocal bool) {
		if c == nil {
			return
		}
		if c.OpConditions != nil {
			for _, condition := range c.OpConditions.Data() {
				if condition == nil || condition.Pushdown {
					continue
				}
				if condition.Code == explain.OpConditionCodeEq && condition.Value == nil {
					if binary, ok := condition.Expr.(*parser.BinaryOperationExpr); ok && binary.Op == parser.OpEQ {
						left, leftOK := binary.L.(*parser.ColumnNameExpr)
						right, rightOK := binary.R.(*parser.ColumnNameExpr)
						if leftOK && rightOK && left.Name != nil && right.Name != nil &&
							left.Name.CachedTableRef != nil && right.Name.CachedTableRef != nil {
							if right.Name.CachedTableRef.Source == pt.GetTable() {
								left, right = right, left
							}
							if left.Name.CachedTableRef.Source == pt.GetTable() {
								otherSource := right.Name.CachedTableRef.Source
								if otherSource != nil && !sameBlockSources[otherSource] &&
									(ancestorSources == nil || ancestorSources[otherSource]) {
									addCorr(left.Name.GetColumnNameL())
									continue
								}
							}
						}
					}
				}
				if collectLocal && opConditionBelongsToVirtualTable(condition, pt) {
					addLocal(condition.ColumnL)
				}
			}
		}
		if collectLocal && c.OtherConditions != nil {
			for _, expr := range c.OtherConditions.Data() {
				collectExprColumnsForSource(expr, pt.GetTable(), addLocal)
			}
		}
	}
	scanConjunct(conjunct, true)
	if enclosingBlock != nil && enclosingBlock != pt && enclosingBlock.WhereDNF != nil &&
		!enclosingBlock.WhereDNF.Overflow && len(enclosingBlock.WhereDNF.Conjuncts) == 1 {
		scanConjunct(enclosingBlock.WhereDNF.Conjuncts[0], false)
	}
	for _, child := range pt.WhereSubs {
		if child != nil && child.WhereExpr != nil {
			collectExprColumnsForSource(child.WhereExpr, pt.GetTable(), addLocal)
		}
	}
	return true, corrCols, localCols
}

func collectExprColumnsForSource(expr parser.ExprNode, source parser.ResultSetNode, add func(string)) {
	if expr == nil || source == nil {
		return
	}
	switch node := expr.(type) {
	case *parser.ColumnNameExpr:
		if node.Name != nil && node.Name.CachedTableRef != nil && node.Name.CachedTableRef.Source == source {
			add(node.Name.GetColumnNameL())
		}
	case *parser.ParenthesesExpr:
		collectExprColumnsForSource(node.Expr, source, add)
	case *parser.UnaryOperationExpr:
		collectExprColumnsForSource(node.V, source, add)
	case *parser.BinaryOperationExpr:
		collectExprColumnsForSource(node.L, source, add)
		collectExprColumnsForSource(node.R, source, add)
	case *parser.BetweenExpr:
		collectExprColumnsForSource(node.Expr, source, add)
		collectExprColumnsForSource(node.Left, source, add)
		collectExprColumnsForSource(node.Right, source, add)
	case *parser.PatternInExpr:
		collectExprColumnsForSource(node.Expr, source, add)
		for _, item := range node.List {
			collectExprColumnsForSource(item, source, add)
		}
	case *parser.PatternLikeOrIlikeExpr:
		collectExprColumnsForSource(node.Expr, source, add)
		collectExprColumnsForSource(node.Pattern, source, add)
	case *parser.IsNullExpr:
		collectExprColumnsForSource(node.Expr, source, add)
	case *parser.FuncCallExpr:
		for _, arg := range node.Args {
			collectExprColumnsForSource(arg, source, add)
		}
	case *parser.CaseExpr:
		collectExprColumnsForSource(node.Value, source, add)
		for _, w := range node.WhenClauses {
			if w != nil {
				collectExprColumnsForSource(w.Expr, source, add)
				collectExprColumnsForSource(w.Result, source, add)
			}
		}
		collectExprColumnsForSource(node.ElseClause, source, add)
	}
}

// correlatedExistsDriverRoles extracts bound local equality columns and
// ancestor-bound correlation columns for any physical relation inside a
// correlated EXISTS subquery block (leaf or intermediate level), without
// encoding B-tree index shapes in the rule layer.
func correlatedExistsDriverRoles(rootVTable, pt *explain.VirtualTable, info *db.TableInfo,
	conjunct *explain.Conjunct) (localCols, corrCols []string) {
	if info == nil || info.Meta == nil || !strings.EqualFold(info.Meta.Engine, "InnoDB") ||
		pt == nil || pt.GetTable() == nil || len(pt.SelectSubs) != 0 ||
		pt.WhereDNF == nil || pt.WhereDNF.Overflow ||
		len(pt.WhereDNF.Conjuncts) != 1 || conjunct == nil || conjunct.OpConditions == nil {
		return nil, nil
	}
	// Match the whole-query detail/intermediate driver, which requires EXISTS
	// semijoin support (MySQL 8.0.16+). Older servers retain ordinary lookups.
	stats := info.GetStats()
	if stats == nil || !stats.MySQLVersion.IsMySQL() || !stats.MySQLVersion.GEV8() ||
		(stats.MySQLVersion.Major == 8 && stats.MySQLVersion.Minor == 0 && stats.MySQLVersion.Patch < 16) {
		return nil, nil
	}
	inExists, enclosingBlock, sameBlockSources, ancestorSources := correlatedExistsBlockContext(rootVTable, pt)
	if !inExists {
		return nil, nil
	}
	eligible := func(col string) bool {
		return indexColumnsExist(info, []string{col}) && !isUnsupportedIndexColumnType(getColumnDataType(info, col))
	}
	localSeen := make(map[string]bool)
	corrSeen := make(map[string]bool)
	scanConjunct := func(c *explain.Conjunct, collectLocal bool) {
		if c == nil || c.OpConditions == nil {
			return
		}
		for _, condition := range c.OpConditions.Data() {
			if condition == nil || condition.Code != explain.OpConditionCodeEq || condition.Pushdown {
				continue
			}
			if condition.Value != nil {
				if !collectLocal || !opConditionBelongsToVirtualTable(condition, pt) {
					continue
				}
				col := condition.ColumnL
				if col != "" && !localSeen[col] && eligible(col) {
					localSeen[col] = true
					localCols = append(localCols, col)
				}
				continue
			}
			binary, ok := condition.Expr.(*parser.BinaryOperationExpr)
			if !ok || binary.Op != parser.OpEQ {
				continue
			}
			left, leftOK := binary.L.(*parser.ColumnNameExpr)
			right, rightOK := binary.R.(*parser.ColumnNameExpr)
			if !leftOK || !rightOK || left.Name == nil || right.Name == nil || left.Name.CachedTableRef == nil || right.Name.CachedTableRef == nil {
				continue
			}
			if right.Name.CachedTableRef.Source == pt.GetTable() {
				left, right = right, left
			}
			if left.Name.CachedTableRef.Source != pt.GetTable() {
				continue
			}
			otherSource := right.Name.CachedTableRef.Source
			if otherSource == nil || sameBlockSources[otherSource] {
				continue
			}
			if ancestorSources != nil && !ancestorSources[otherSource] {
				continue
			}
			col := left.Name.GetColumnNameL()
			meta := info.GetColumn(col)
			if col != "" && !corrSeen[col] && meta != nil && eligible(col) {
				corrSeen[col] = true
				corrCols = append(corrCols, col)
			}
		}
	}
	scanConjunct(conjunct, true)
	if enclosingBlock != nil && enclosingBlock != pt && enclosingBlock.WhereDNF != nil {
		if enclosingBlock.WhereDNF.Overflow || len(enclosingBlock.WhereDNF.Conjuncts) != 1 {
			return nil, nil
		}
		scanConjunct(enclosingBlock.WhereDNF.Conjuncts[0], false)
	}
	if len(localCols) == 0 || len(corrCols) == 0 {
		return nil, nil
	}
	return localCols, corrCols
}

func opConditionBelongsToVirtualTable(condition *explain.OpCondition, pt *explain.VirtualTable) bool {
	if condition == nil || pt == nil {
		return false
	}
	if condition.RealTableL != "" && !strings.EqualFold(condition.RealTableL, pt.GetRealNameL()) {
		return false
	}
	if condition.TableL != "" {
		if pt.GetNameL() != "" && strings.EqualFold(condition.TableL, pt.GetNameL()) {
			return true
		}
		if pt.GetRealNameL() != "" && strings.EqualFold(condition.TableL, pt.GetRealNameL()) {
			return true
		}
		return false
	}
	return true
}

// correlatedExistsBlockContext determines whether pt belongs to a positive
// EXISTS subquery block and returns that block's root VirtualTable along with
// the relation sources in pt's own query block and in its strictly enclosing
// ancestor query blocks.
func correlatedExistsBlockContext(rootVTable, pt *explain.VirtualTable) (
	inExists bool, enclosingBlock *explain.VirtualTable, sameBlockSources, ancestorSources map[parser.ResultSetNode]bool) {
	sameBlockSources = map[parser.ResultSetNode]bool{pt.GetTable(): true}
	if stmt, ok := pt.StmtNode.(*parser.SelectStmt); ok && stmt.From != nil && stmt.From.TableRefs != nil {
		collectSelectFromTableSources(stmt.From.TableRefs, sameBlockSources)
	}
	if rootVTable == nil {
		// Isolated callers without a full VirtualTable tree rely on the
		// positive-EXISTS scope bit computed by VirtualTableBuilder so
		// NOT EXISTS, IN, scalar subqueries, and derived tables fail closed.
		if !pt.InPositiveExists() {
			return false, nil, sameBlockSources, nil
		}
		if _, ok := pt.StmtNode.(*parser.SelectStmt); !ok {
			return false, nil, sameBlockSources, nil
		}
		return true, pt, sameBlockSources, nil
	}

	var ancestorBlocks map[int]bool
	var found bool
	var walk func(node *explain.VirtualTable, enclosingExists bool, blockRoot *explain.VirtualTable, activeBlockID int, ancestors map[int]bool)
	walk = func(node *explain.VirtualTable, enclosingExists bool, blockRoot *explain.VirtualTable, activeBlockID int, ancestors map[int]bool) {
		if node == nil || found {
			return
		}
		if node == pt {
			inExists = enclosingExists
			enclosingBlock = blockRoot
			ancestorBlocks = ancestors
			found = true
			return
		}
		if node.QueryBlockID != 0 {
			activeBlockID = node.QueryBlockID
		}
		for _, cte := range node.CTEDefs {
			walk(cte, false, nil, 0, nil)
		}
		for _, child := range node.Children {
			childExists := enclosingExists
			childBlock := blockRoot
			childBlockID := activeBlockID
			childAncestors := ancestors
			if child != nil && ((child.QueryBlockID != 0 && activeBlockID != 0 && child.QueryBlockID != activeBlockID) ||
				child.Type == explain.VTableSubquery || child.Type == explain.VTableUnion || child.Type == explain.VTableCTE) {
				// Entering a derived table or distinct FROM block resets EXISTS scope.
				childExists = false
				childBlock = nil
				childBlockID = child.QueryBlockID
			}
			walk(child, childExists, childBlock, childBlockID, childAncestors)
		}
		nextAncestors := cloneBlockIDSet(ancestors)
		if activeBlockID > 0 {
			nextAncestors[activeBlockID] = true
		}
		for _, sub := range node.SelectSubs {
			walk(sub, false, nil, 0, nextAncestors)
		}
		whereExpr := node.WhereExpr
		if whereExpr == nil {
			if sel, ok := node.StmtNode.(*parser.SelectStmt); ok {
				whereExpr = sel.Where
			}
		}
		for _, sub := range node.WhereSubs {
			subExists := sub != nil && isPositiveExistsSubqueryInWhere(whereExpr, sub.StmtNode)
			var nextBlock *explain.VirtualTable
			subBlockID := 0
			if sub != nil {
				subBlockID = sub.QueryBlockID
			}
			if subExists {
				nextBlock = sub
			}
			walk(sub, subExists, nextBlock, subBlockID, nextAncestors)
		}
	}
	walk(rootVTable, false, nil, 0, nil)
	if !found || !inExists {
		return false, nil, sameBlockSources, nil
	}

	ancestorSources = make(map[parser.ResultSetNode]bool)
	for _, phys := range rootVTable.AllPhysicalTables() {
		if phys == nil || phys.GetTable() == nil {
			continue
		}
		if phys.QueryBlockID == pt.QueryBlockID {
			sameBlockSources[phys.GetTable()] = true
		} else if ancestorBlocks[phys.QueryBlockID] {
			ancestorSources[phys.GetTable()] = true
		}
	}
	return true, enclosingBlock, sameBlockSources, ancestorSources
}

func cloneBlockIDSet(src map[int]bool) map[int]bool {
	dst := make(map[int]bool, len(src)+1)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func collectSelectFromTableSources(node parser.ResultSetNode, dst map[parser.ResultSetNode]bool) {
	switch n := node.(type) {
	case *parser.Join:
		if n != nil {
			collectSelectFromTableSources(n.Left, dst)
			collectSelectFromTableSources(n.Right, dst)
		}
	case *parser.TableSource:
		if n != nil && n.Source != nil {
			dst[n.Source] = true
		}
	case *parser.TableName:
		if n != nil {
			dst[n] = true
		}
	}
}

func isPositiveExistsSubqueryInWhere(where parser.ExprNode, subStmt parser.StmtNode) bool {
	if where == nil || subStmt == nil {
		return false
	}
	switch e := where.(type) {
	case *parser.ParenthesesExpr:
		return isPositiveExistsSubqueryInWhere(e.Expr, subStmt)
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpLogicAnd {
			return isPositiveExistsSubqueryInWhere(e.L, subStmt) || isPositiveExistsSubqueryInWhere(e.R, subStmt)
		}
	case *parser.ExistsSubqueryExpr:
		if e.Not {
			return false
		}
		if sub, ok := e.Sel.(*parser.SubqueryExpr); ok {
			if queryStmt, ok := sub.Query.(parser.StmtNode); ok {
				return queryStmt == subStmt
			}
		}
	}
	return false
}

// joinPatternSuggestions also covers lookup-only queries that never enter the
// missing-filter path. Existing diagnostics and their narrow lookup stay intact.
func joinPatternSuggestions(ctx *AnalyzeContext, pt *explain.VirtualTable, issue *Issue, existing []*Suggestion) []*Suggestion {
	info := ctx.TableInfoOf(pt)
	if info == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, suggestion := range existing {
		seen[joinColsToString(suggestion.IndexColumns)] = true
	}
	conjuncts := []*explain.Conjunct{nil}
	if pt.WhereDNF != nil && len(pt.WhereDNF.Conjuncts) > 0 {
		conjuncts = pt.WhereDNF.Conjuncts
	}
	var suggestions []*Suggestion
	for _, conjunct := range conjuncts {
		cc := &classifiedColumns{}
		if conjunct != nil {
			cc, _ = classifyColumnsFromConjunct(conjunct, pt, info, pt.GetRealNameL(), ctx.Language, ctx.Catalog, ctx.OptimizationConfig)
		}
		pattern := indexPatternForTable(ctx.VTable, pt, info, conjunct, cc)
		for _, columns := range cost.PatternIndexAlternatives(pattern, candidateMaxColumns(ctx.OptimizationConfig)) {
			key := joinColsToString(columns)
			if seen[key] || existingCoveringIndex(info.GetVirtualIndexes(), columns) != "" {
				continue
			}
			seen[key] = true
			candidate := &candidateIndex{columnNames: columns, candidateType: "PATTERN"}
			if suggestion := buildIndexSuggestion(&AdvisorContext{AnalyzeContext: ctx}, issue.Table, candidate, issue.ID, info); suggestion != nil {
				suggestions = append(suggestions, suggestion)
			}
		}
	}
	return suggestions
}
