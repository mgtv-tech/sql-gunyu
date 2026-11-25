package cost

import (
	"math"
	"sort"
	"strings"

	"github.com/pingcap/tidb/pkg/parser/test_driver"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// Conjunct 级索引匹配逻辑
//
// 将整个 Conjunct（AND 连接的条件组）作为一个整体来匹配复合索引

// ConjunctCostResult 表示单个 Conjunct 的成本评估结果
type ConjunctCostResult struct {
	Conjunct         *explain.Conjunct
	BestIndex        *IndexCandidate
	IndexMatch       *indexMatched
	FinalSelectivity float64
	Cost             *QueryCost
	CanUseIndex      bool
	AccessMethod     AccessMethod
	IsEquality       bool // 是否全部为等值条件
	IsIndexMerge     bool
	MergeType        string
	MergeCandidates  []*IndexCandidate
	ICPSelectivity   float64
	RowsAfterICP     int64
}

// evaluateConjunctIndexAccess 评估单个 Conjunct 的最佳索引访问方式
//
// 算法：
// 1. 遍历所有候选索引
// 2. 对每个索引，检测 Conjunct 是否匹配
// 3. 选择 selectivity 最低（过滤效果最好）的索引
// 4. 计算该索引的访问成本
func evaluateConjunctIndexAccess(ctx *CostContext, conjunct *explain.Conjunct,
	indexes []*db.VirtualIndex, table *explain.VirtualTable, tableInfo *db.TableInfo) *ConjunctCostResult {
	if conjunct == nil || len(indexes) == 0 || tableInfo == nil {
		return &ConjunctCostResult{
			Conjunct:         conjunct,
			CanUseIndex:      false,
			FinalSelectivity: 1.0,
		}
	}

	cache := ctx.sampleMatchCache()

	// 如果没有可索引的条件，直接返回
	if !conjunctHasIndexableConditions(conjunct) {
		selectivity := calculateConjunctSelectivityNoIndexWithCache(conjunct, tableInfo, cache)
		return &ConjunctCostResult{
			Conjunct:         conjunct,
			CanUseIndex:      false,
			FinalSelectivity: selectivity,
		}
	}

	var bestResult *ConjunctCostResult
	var intersectionCandidates []*IndexCandidate
	for _, index := range indexes {
		if index == nil || len(index.ColumnsL) == 0 {
			continue
		}

		// 使用 Conjunct 匹配索引
		match := matchCompositeIndexForConjunct(conjunct, index, tableInfo)
		if match == nil || match.TotalUsableColumns == 0 {
			continue
		}

		// 计算索引选择率（索引扫描的行数）
		var indexSelectivity float64
		if ctx.wholeQueryCost {
			indexSelectivity = workIndexSelectivityWithCache(conjunct, match, tableInfo, cache)
		} else {
			indexSelectivity = calculateIndexSelectivityForConjunctWithCache(conjunct, match, tableInfo, cache)
		}

		// 选择性太差的索引不使用（基于索引选择率判断）
		if !ctx.wholeQueryCost && ((index.Exist && indexSelectivity > 0.5) || (!index.Exist && indexSelectivity > 0.8)) {
			continue
		}

		// 计算最终选择率（包括索引无法覆盖的条件）
		filterSelectivity := calculateUnmatchedConditionsSelectivityWithCache(conjunct, match, tableInfo, cache)
		if match.PrefixTruncatedColumn != "" && indexSelectivity > 0 {
			fullColSel := fullColumnSelectivityForPrefixMatchWithCache(conjunct, match, tableInfo, cache)
			if fullColSel >= 0 && fullColSel < indexSelectivity {
				filterSelectivity *= fullColSel / indexSelectivity
			}
		}
		finalSelectivity := math.Min(indexSelectivity*filterSelectivity, 1.0)

		// 判断是否为等值查询
		isEquality := match.MatchedPrefixLen > 0 && !match.HashRange()
		covering := isCoveringIndex(table, index, tableInfo)
		rorEligible := isEquality || (index.IsPrimary && match.HashRange())
		if rorEligible {
			intersectionCandidates = append(intersectionCandidates, &IndexCandidate{
				Index: index, Selectivity: indexSelectivity, IsEquality: isEquality,
				IsCovering: covering, ROREligible: rorEligible,
			})
		}

		indexRows := int64(math.Max(float64(tableInfo.GetTableRows())*indexSelectivity, 1))
		finalRows := int64(math.Max(float64(tableInfo.GetTableRows())*finalSelectivity, 1))
		inRanges := 1
		if match.InConditionRanges > 1 {
			inRanges = match.InConditionRanges
		}
		icpSelectivity, useICP := indexConditionPushdownSelectivityWithCache(conjunct, match, tableInfo, covering, cache)
		rowsAfterICP := indexRows
		if useICP {
			rowsAfterICP = int64(math.Max(float64(indexRows)*icpSelectivity, 1))
			rowsAfterICP = maxInt64(rowsAfterICP, finalRows)
		}
		accessOptions := indexAccessCostOptions{RowsAfterICP: rowsAfterICP, ICPSelectivity: icpSelectivity,
			UseICP: useICP, ClusterFactor: indexClusterFactor(index)}
		candidateCost := estimateSingleIndexCost80WithOptions(ctx, index, tableInfo, indexSelectivity,
			indexRows, isEquality, covering, accessOptions, inRanges)
		if candidateCost == nil || candidateCost.AccessMethod == AccessMethodTableScan {
			continue
		}
		candidateCost.EstimatedRows = finalRows
		candidateCost.RowsProducedPerJoin = finalRows
		if bestResult == nil || bestResult.Cost == nil || candidateCost.TotalCost < bestResult.Cost.TotalCost ||
			(math.Abs(candidateCost.TotalCost-bestResult.Cost.TotalCost) <= 1e-12 && finalSelectivity < bestResult.FinalSelectivity) {
			bestResult = &ConjunctCostResult{
				Conjunct: conjunct,
				BestIndex: &IndexCandidate{
					Index: index, Selectivity: indexSelectivity, IsEquality: isEquality,
					IsCovering: covering, ROREligible: rorEligible,
				},
				IndexMatch:       match,
				FinalSelectivity: finalSelectivity,
				Cost:             candidateCost,
				CanUseIndex:      true,
				AccessMethod:     AccessMethodIndexRangeScan,
				IsEquality:       isEquality,
				ICPSelectivity:   icpSelectivity,
				RowsAfterICP:     rowsAfterICP,
			}
		}
	}

	// 如果没有找到合适的索引
	if bestResult == nil {
		selectivity := calculateConjunctSelectivityNoIndexWithCache(conjunct, tableInfo, cache)
		return &ConjunctCostResult{
			Conjunct:         conjunct,
			CanUseIndex:      false,
			FinalSelectivity: selectivity,
		}
	}

	// 计算成本
	tableRows := tableInfo.GetTableRows()

	// 索引扫描行数（用于 I/O 成本计算）
	// 使用索引选择率（BestIndex.Selectivity）而不是最终选择率
	indexRows := int64(math.Max(float64(tableRows)*bestResult.BestIndex.Selectivity, 1))

	// 最终返回行数
	finalRows := int64(math.Max(float64(tableRows)*bestResult.FinalSelectivity, 1))

	// 成本计算使用索引扫描行数
	// 传递 IN 展开的范围数，用于正确计算范围扫描成本
	inRanges := 1
	if bestResult.IndexMatch != nil && bestResult.IndexMatch.InConditionRanges > 1 {
		inRanges = bestResult.IndexMatch.InConditionRanges
	}
	bestResult.Cost = estimateSingleIndexCost80WithOptions(ctx, bestResult.BestIndex.Index, tableInfo,
		bestResult.BestIndex.Selectivity, indexRows, bestResult.IsEquality,
		bestResult.BestIndex.IsCovering, indexAccessCostOptions{
			RowsAfterICP: bestResult.RowsAfterICP, ICPSelectivity: bestResult.ICPSelectivity,
			UseICP:        bestResult.RowsAfterICP > 0 && bestResult.RowsAfterICP < indexRows,
			ClusterFactor: indexClusterFactor(bestResult.BestIndex.Index),
		}, inRanges)

	// 更新最终返回行数
	if bestResult.Cost != nil {
		if bestResult.Cost.AccessMethod == AccessMethodTableScan {
			// 如果最终选择全表扫描，说明索引成本太高，标记为不使用索引
			bestResult.CanUseIndex = false
			bestResult.AccessMethod = AccessMethodTableScan
		} else {
			bestResult.Cost.EstimatedRows = finalRows
		}
		bestResult.Cost.RowsProducedPerJoin = finalRows
	}

	intersectionSelectivity := calculateConjunctSelectivityNoIndexWithCache(conjunct, tableInfo, cache)
	intersectionRows := int64(math.Max(float64(tableRows)*intersectionSelectivity, 1))
	if indexMergeSwitchEnabled(tableInfo, "intersection") {
		if intersection := bestConjunctIntersectionCost(ctx, intersectionCandidates, tableInfo,
			intersectionSelectivity, intersectionRows); intersection != nil &&
			(bestResult.Cost == nil || intersection.TotalCost < bestResult.Cost.TotalCost) {
			bestResult.Cost = intersection
			bestResult.FinalSelectivity = intersectionSelectivity
			bestResult.AccessMethod = AccessMethodIndexRangeScan
			bestResult.IsIndexMerge = true
			bestResult.MergeType = "intersect"
			bestResult.MergeCandidates = indexCandidatesFromCost(intersectionCandidates, intersection)
			bestResult.Cost.EstimatedRows = intersectionRows
			bestResult.Cost.RowsProducedPerJoin = intersectionRows
		}
	}

	return bestResult
}

func indexMergeSwitchEnabled(info *db.TableInfo, strategy string) bool {
	if info == nil || info.Stats == nil || info.Stats.OptimizerSwitches == nil {
		return true
	}
	switches := info.Stats.OptimizerSwitches
	if !switches.IndexMerge {
		return false
	}
	switch strategy {
	case "intersection":
		return switches.IndexMergeIntersection
	case "union":
		return switches.IndexMergeUnion
	case "sort_union":
		return switches.IndexMergeSort
	default:
		return true
	}
}

func indexClusterFactor(index *db.VirtualIndex) float64 {
	if index != nil && index.GetStatistics() != nil && index.GetStatistics().ClusterFactorValid {
		return index.GetStatistics().ClusterFactor
	}
	return 0.75
}

func indexCandidatesFromCost(candidates []*IndexCandidate, cost *QueryCost) []*IndexCandidate {
	if cost == nil {
		return nil
	}
	wanted := make(map[string]bool, len(cost.indexesUsed))
	for _, name := range cost.indexesUsed {
		wanted[name] = true
	}
	result := make([]*IndexCandidate, 0, len(wanted))
	for _, candidate := range candidates {
		if candidate != nil && candidate.Index != nil && wanted[candidate.Index.Name] {
			result = append(result, candidate)
		}
	}
	return result
}

func indexConditionPushdownSelectivity(conjunct *explain.Conjunct, match *indexMatched,
	tableInfo *db.TableInfo, covering bool) (float64, bool) {
	return indexConditionPushdownSelectivityWithCache(conjunct, match, tableInfo, covering, nil)
}

func indexConditionPushdownSelectivityWithCache(conjunct *explain.Conjunct, match *indexMatched,
	tableInfo *db.TableInfo, covering bool, cache *db.SampleMatchCache) (float64, bool) {
	if covering || conjunct == nil || match == nil || match.Index == nil || tableInfo == nil {
		return 1, false
	}
	if tableInfo.Stats != nil && tableInfo.Stats.OptimizerSwitches != nil &&
		!tableInfo.Stats.OptimizerSwitches.IndexConditionPushdown {
		return 1, false
	}
	usable := make(map[string]bool)
	for _, column := range match.GetUsableColumns() {
		usable[column] = true
	}
	selectivity := float64(1)
	matched := false
	evaluated := make(map[parser.ExprNode]bool)
	for _, condition := range conjunct.OpConditions.Data() {
		if condition == nil || condition.Expr == nil || usable[condition.ColumnL] ||
			!indexColumnSupportsICP(match.Index, condition.ColumnL) || evaluated[condition.Expr] {
			continue
		}
		evaluated[condition.Expr] = true
		selectivity *= estimateExprTreeSelectivityWithCache(condition.Expr, tableInfo, cache)
		matched = true
	}
	for _, expression := range conjunct.OtherConditions.Data() {
		if match.MatchedOtherExprs[expression] {
			continue
		}
		columns := expressionColumnNames(expression)
		if len(columns) == 0 {
			continue
		}
		covered := true
		for _, column := range columns {
			if !indexColumnSupportsICP(match.Index, column) {
				covered = false
				break
			}
		}
		if covered {
			selectivity *= estimateExprTreeSelectivityWithCache(expression, tableInfo, cache)
			matched = true
		}
	}
	return clampSelectivity(selectivity), matched
}

func expressionColumnNames(expr parser.ExprNode) []string {
	seen := make(map[string]bool)
	var visit func(parser.ExprNode)
	visit = func(node parser.ExprNode) {
		switch value := node.(type) {
		case *parser.ColumnNameExpr:
			if value.Name != nil {
				seen[strings.ToLower(value.Name.GetColumnNameL())] = true
			}
		case *parser.ParenthesesExpr:
			visit(value.Expr)
		case *parser.BinaryOperationExpr:
			visit(value.L)
			visit(value.R)
		case *parser.UnaryOperationExpr:
			visit(value.V)
		case *parser.PatternInExpr:
			visit(value.Expr)
			for _, item := range value.List {
				visit(item)
			}
		case *parser.BetweenExpr:
			visit(value.Expr)
			visit(value.Left)
			visit(value.Right)
		case *parser.PatternLikeOrIlikeExpr:
			visit(value.Expr)
			visit(value.Pattern)
		case *parser.IsNullExpr:
			visit(value.Expr)
		case *parser.FuncCallExpr:
			for _, item := range value.Args {
				visit(item)
			}
		}
	}
	visit(expr)
	result := make([]string, 0, len(seen))
	for column := range seen {
		result = append(result, column)
	}
	sort.Strings(result)
	return result
}

func bestConjunctIntersectionCost(ctx *CostContext, candidates []*IndexCandidate, tableInfo *db.TableInfo,
	combinedSelectivity float64, estimatedRows int64) *QueryCost {
	if len(candidates) < 2 {
		return nil
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].Selectivity < candidates[j].Selectivity
	})
	var best *QueryCost
	var search func(start int, selected []*IndexCandidate)
	search = func(start int, selected []*IndexCandidate) {
		if len(selected) >= 2 {
			intersectionSelectivity := float64(1)
			for _, candidate := range selected {
				intersectionSelectivity *= candidate.Selectivity
			}
			minimumSelectivity := 1 / math.Max(float64(tableInfo.GetTableRows()), 1)
			intersectionSelectivity = math.Max(intersectionSelectivity, minimumSelectivity)
			intersectionRows := int64(math.Max(float64(tableInfo.GetTableRows())*intersectionSelectivity, 1))
			cost := estimateIndexMergeIntersectionCandidates(ctx, selected, tableInfo, intersectionSelectivity, intersectionRows)
			if cost != nil {
				cost.EstimatedRows = estimatedRows
				cost.RowsProducedPerJoin = estimatedRows
				cost.Filtered = combinedSelectivity * 100
			}
			if cost != nil && (best == nil || cost.TotalCost < best.TotalCost) {
				best = cost
			}
		}
		if len(selected) == 5 {
			return
		}
		for i := start; i < len(candidates); i++ {
			if intersectionCandidateOverlaps(selected, candidates[i]) {
				continue
			}
			search(i+1, append(selected, candidates[i]))
		}
	}
	search(0, nil)
	return best
}

func intersectionCandidateOverlaps(selected []*IndexCandidate, candidate *IndexCandidate) bool {
	if candidate == nil || candidate.Index == nil || len(candidate.Index.ColumnsL) == 0 {
		return true
	}
	for _, existing := range selected {
		if existing == nil || existing.Index == nil || len(existing.Index.ColumnsL) == 0 {
			continue
		}
		if existing.Index.Name == candidate.Index.Name || indexColumnsOverlap(existing.Index, candidate.Index) {
			return true
		}
	}
	return false
}

func indexColumnsOverlap(left, right *db.VirtualIndex) bool {
	if left == nil || right == nil {
		return false
	}
	columns := make(map[string]bool, len(left.ColumnsL))
	for _, column := range left.ColumnsL {
		columns[column] = true
	}
	for _, column := range right.ColumnsL {
		if columns[column] {
			return true
		}
	}
	return false
}

// MaxInValuesForIndexDive is the MySQL 5.7+/8.0 default eq_range_index_dive_limit.
// matchCompositeIndexForConjunct uses db.IndexDiveLimit, which is 10 for MySQL
// 5.6 statistics and this value when no server limit was captured.
const MaxInValuesForIndexDive = 200

// matchCompositeIndexForConjunct 使用 Conjunct 匹配索引
//
// MySQL 索引使用规则：
// 1. 等值条件必须匹配连续的前缀列
// 2. IN 条件可以作为等值前缀的一部分（MySQL 会展开为多个等值条件进行 Index Dive）
// 3. 范围条件可以用在等值/IN 前缀之后的下一列
// 4. 范围条件之后的列无法使用索引
func matchCompositeIndexForConjunct(conjunct *explain.Conjunct, index *db.VirtualIndex,
	tableInfo *db.TableInfo) *indexMatched {
	if index == nil || len(index.ColumnsL) == 0 || conjunct == nil {
		return nil
	}

	match := &indexMatched{
		Index:              index,
		MatchedPrefixLen:   0,
		InConditionColumns: make([]string, 0),
		InConditionRanges:  1,
	}

	indexTableL := index.TableL
	// 检查连续的前缀列是否有等值、NULL 安全等值、IS NULL 或 IN 条件
prefix:
	for i, colL := range index.ColumnsL {
		part := index.PartOrder(i)
		if part.Expression {
			break prefix
		}
		if part.Unordered && !indexAllowsHashLookup(index, tableInfo) {
			break prefix
		}
		knownPrefix := part.WidthKnown && !part.FullWidth

		// 1. 检查等值条件（仅允许常量字面量或参数占位符，排除 col1 = col2 与 col = NULL）
		eqConds := indexableEqConditionsForColumn(conjunct, indexTableL, colL)
		if len(eqConds) > 0 {
			for _, cond := range eqConds {
				if numericComparisonOnStringKey(tableInfo, colL, cond.Value) {
					break prefix
				}
			}
			if knownPrefix {
				if part.Unordered {
					break prefix
				}
				match.RangeColumn = colL
				match.PrefixTruncatedColumn = colL
				match.TotalUsableColumns = match.MatchedPrefixLen + 1
				break prefix
			}
			match.MatchedPrefixLen = i + 1
			continue prefix
		}

		// 1b. 检查 IS NULL 与 <=> (NULL-safe equal) 条件
		otherEqs := otherEqualityConditionsForColumn(conjunct, indexTableL, colL)
		if len(otherEqs) > 0 {
			nullMatch := false
			var nonNullVal any
			valid := true
			for _, m := range otherEqs {
				if m.isNull {
					nullMatch = true
					continue
				}
				if numericComparisonOnStringKey(tableInfo, colL, m.value) {
					valid = false
					break
				}
				if nonNullVal == nil && m.value != nil {
					nonNullVal = m.value
				}
			}
			if !valid {
				break prefix
			}
			if match.MatchedOtherExprs == nil {
				match.MatchedOtherExprs = make(map[parser.ExprNode]bool, len(otherEqs))
			}
			for _, m := range otherEqs {
				match.MatchedOtherExprs[m.expr] = true
			}
			if nullMatch {
				if match.NullMatchedColumns == nil {
					match.NullMatchedColumns = make(map[string]bool)
				}
				match.NullMatchedColumns[colL] = true
				match.MatchedPrefixLen = i + 1
				continue prefix
			}
			if nonNullVal != nil {
				if match.NullSafeEqValues == nil {
					match.NullSafeEqValues = make(map[string]any)
				}
				match.NullSafeEqValues[colL] = nonNullVal
			}
			if knownPrefix {
				if part.Unordered {
					break prefix
				}
				match.RangeColumn = colL
				match.PrefixTruncatedColumn = colL
				match.TotalUsableColumns = match.MatchedPrefixLen + 1
				break prefix
			}
			match.MatchedPrefixLen = i + 1
			continue prefix
		}

		// 2. 检查 IN 条件
		inConds := conjunctConditionsForColumn(conjunct, indexTableL, colL, explain.OpConditionCodeIn)
		if len(inConds) > 0 {
			for _, cond := range inConds {
				inVals, _ := cond.Value.([]any)
				for _, value := range inVals {
					if numericComparisonOnStringKey(tableInfo, colL, value) {
						break prefix
					}
				}
				// Bound values omit both NULL and operands that could not
				// be resolved to literals. Only NULL can be ignored here.
				if expr, ok := cond.Expr.(*parser.PatternInExpr); ok && len(inVals) < len(expr.List) {
					missing := len(expr.List) - len(inVals)
					for _, item := range expr.List {
						if isNullValue(item) {
							missing--
						}
						if missing == 0 {
							break
						}
					}
					if missing != 0 {
						break prefix
					}
				}
				// Bound IN values exclude NULL; cost estimation assumes unique input values.
				probes := len(inVals)
				if probes == 0 {
					continue
				}
				if knownPrefix {
					if part.Unordered {
						break prefix
					}
					match.RangeColumn = colL
					match.PrefixTruncatedColumn = colL
					match.TotalUsableColumns = match.MatchedPrefixLen + 1
					break prefix
				}
				// Count expanded equality tuples. Divide before multiplying
				// so very large lists cannot overflow the probe count.
				if probes <= (db.IndexDiveLimit(tableInfo)-1)/match.InConditionRanges {
					match.MatchedPrefixLen = i + 1
					match.InConditionColumns = append(match.InConditionColumns, colL)
					match.InConditionRanges *= probes
					continue prefix
				}
				if part.Unordered {
					break prefix
				}
				match.RangeColumn = colL
				match.TotalUsableColumns = match.MatchedPrefixLen + 1
				break
			}
			break
		}

		// 3. 检查范围条件（BETWEEN, >, < 等，仅允许有序索引与字面量/参数边界）
		if !part.Unordered {
			if conds := indexableRangeConditionsForColumn(conjunct, indexTableL, colL); len(conds) > 0 {
				for _, cond := range conds {
					lower, upper, _, _ := rangeBoundsForOpCondition(cond, colL)
					if numericComparisonOnStringKey(tableInfo, colL, lower) || numericComparisonOnStringKey(tableInfo, colL, upper) {
						break prefix
					}
				}
				match.RangeColumn = colL
				if knownPrefix {
					match.PrefixTruncatedColumn = colL
				}
				match.TotalUsableColumns = match.MatchedPrefixLen + 1
				break prefix // 范围条件后的列无法使用索引
			}

			// 4. 检查 LIKE 条件（前缀匹配，仅允许有序索引）
			if conds := conjunctConditionsForColumn(conjunct, indexTableL, colL, explain.OpConditionCodeLike); len(conds) > 0 {
				match.RangeColumn = colL
				if knownPrefix {
					match.PrefixTruncatedColumn = colL
				}
				match.TotalUsableColumns = match.MatchedPrefixLen + 1
				break
			}
		}

		// 5. 没有匹配的条件，结束
		match.TotalUsableColumns = match.MatchedPrefixLen
		break
	}

	// MEMORY HASH indexes require full-key equality and cannot do partial-prefix or range lookups.
	if len(index.ColumnsL) > 0 && index.PartOrder(0).Unordered &&
		(match.MatchedPrefixLen < len(index.ColumnsL) || match.HashRange()) {
		match.MatchedPrefixLen = 0
		match.RangeColumn = ""
		match.PrefixTruncatedColumn = ""
		match.TotalUsableColumns = 0
		match.InConditionColumns = nil
		match.InConditionRanges = 1
		match.MatchedOtherExprs = nil
		match.NullMatchedColumns = nil
		match.NullSafeEqValues = nil
	}

	// 确保 TotalUsableColumns 有值
	if match.TotalUsableColumns == 0 {
		match.TotalUsableColumns = match.MatchedPrefixLen
	}
	return match
}

type otherEqMatch struct {
	expr   parser.ExprNode
	value  any
	isNull bool
}

func indexAllowsHashLookup(index *db.VirtualIndex, tableInfo *db.TableInfo) bool {
	if index == nil || tableInfo == nil || tableInfo.Meta == nil {
		return false
	}
	return strings.EqualFold(tableInfo.Meta.Engine, "MEMORY")
}

func indexColumnSupportsICP(index *db.VirtualIndex, colL string) bool {
	if index == nil || colL == "" {
		return false
	}
	for i, c := range index.ColumnsL {
		if !strings.EqualFold(c, colL) {
			continue
		}
		part := index.PartOrder(i)
		if part.Expression || part.Unordered || (part.WidthKnown && !part.FullWidth) {
			return false
		}
		return true
	}
	return false
}

func isParamMarkerExpr(expr parser.ExprNode) bool {
	for expr != nil {
		switch e := expr.(type) {
		case *parser.ParenthesesExpr:
			expr = e.Expr
		case *parser.ValueExpr:
			return e.GetFlag()&parser.FlagHasParamMarker != 0
		default:
			return false
		}
	}
	return false
}

func unwrapParensExpr(expr parser.ExprNode) parser.ExprNode {
	for {
		p, ok := expr.(*parser.ParenthesesExpr)
		if !ok || p == nil {
			return expr
		}
		expr = p.Expr
	}
}

func binaryOtherOperandForColumn(bin *parser.BinaryOperationExpr, colL string) (parser.ExprNode, bool) {
	if bin == nil {
		return nil, false
	}
	leftCol := parser.ExtractColumnNameL(bin.L)
	rightCol := parser.ExtractColumnNameL(bin.R)
	if leftCol == colL && rightCol != colL {
		return bin.R, true
	}
	if rightCol == colL && leftCol != colL {
		return bin.L, true
	}
	return nil, false
}

func eqConditionIsIndexable(cond *explain.OpCondition, colL string) bool {
	if cond == nil || cond.Code != explain.OpConditionCodeEq {
		return false
	}
	if cond.Value != nil {
		return true
	}
	bin, ok := unwrapParensExpr(cond.Expr).(*parser.BinaryOperationExpr)
	if !ok || bin.Op != parser.OpEQ {
		return false
	}
	other, ok := binaryOtherOperandForColumn(bin, colL)
	return ok && isParamMarkerExpr(other)
}

func rangeConditionIsIndexable(cond *explain.OpCondition, colL string) bool {
	if cond == nil || cond.Code != explain.OpConditionCodeRange {
		return false
	}
	lower, upper, _, _ := rangeBoundsForOpCondition(cond, colL)
	if lower != nil || upper != nil {
		return true
	}
	bin, ok := unwrapParensExpr(cond.Expr).(*parser.BinaryOperationExpr)
	if !ok {
		return false
	}
	switch bin.Op {
	case parser.OpGT, parser.OpGE, parser.OpLT, parser.OpLE:
	default:
		return false
	}
	other, ok := binaryOtherOperandForColumn(bin, colL)
	return ok && isParamMarkerExpr(other)
}

func indexableEqConditionsForColumn(conjunct *explain.Conjunct, tableL, colL string) []*explain.OpCondition {
	raw := conjunctConditionsForColumn(conjunct, tableL, colL, explain.OpConditionCodeEq)
	if len(raw) == 0 {
		return nil
	}
	var out []*explain.OpCondition
	for _, cond := range raw {
		if eqConditionIsIndexable(cond, colL) {
			out = append(out, cond)
		}
	}
	return out
}

func indexableRangeConditionsForColumn(conjunct *explain.Conjunct, tableL, colL string) []*explain.OpCondition {
	raw := conjunctConditionsForColumn(conjunct, tableL, colL, explain.OpConditionCodeRange)
	if len(raw) == 0 {
		return nil
	}
	var out []*explain.OpCondition
	for _, cond := range raw {
		if rangeConditionIsIndexable(cond, colL) {
			out = append(out, cond)
		}
	}
	return out
}

func otherEqualityConditionsForColumn(conjunct *explain.Conjunct, tableL, colL string) []otherEqMatch {
	if conjunct == nil || conjunct.OtherConditions == nil || colL == "" {
		return nil
	}
	var exact, fallback []otherEqMatch
	appendMatch := func(colTableL string, m otherEqMatch) {
		if tableL == "" || colTableL == "" || colTableL == tableL {
			exact = append(exact, m)
			return
		}
		fallback = append(fallback, m)
	}
	for _, expr := range conjunct.OtherConditions.Data() {
		unwrapped := unwrapParensExpr(expr)
		switch e := unwrapped.(type) {
		case *parser.IsNullExpr:
			if e.Not {
				continue
			}
			_, tblL, cL := parser.ExtractColumnSchemaTableNameL(e.Expr)
			if cL == colL {
				appendMatch(tblL, otherEqMatch{expr: expr, isNull: true})
			}
		case *parser.BinaryOperationExpr:
			if e.Op != parser.OpNullEQ {
				continue
			}
			_, lTbl, lCol := parser.ExtractColumnSchemaTableNameL(e.L)
			_, rTbl, rCol := parser.ExtractColumnSchemaTableNameL(e.R)
			var other parser.ExprNode
			var tblL string
			switch {
			case lCol == colL && rCol == "":
				other, tblL = e.R, lTbl
			case rCol == colL && lCol == "":
				other, tblL = e.L, rTbl
			default:
				continue
			}
			if isNullValue(other) {
				appendMatch(tblL, otherEqMatch{expr: expr, isNull: true})
			} else if val := parser.ExtractValueFromExpr(other); val != nil {
				appendMatch(tblL, otherEqMatch{expr: expr, value: val})
			} else if isParamMarkerExpr(other) {
				appendMatch(tblL, otherEqMatch{expr: expr})
			}
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return fallback
}

func conjunctHasIndexableConditions(conjunct *explain.Conjunct) bool {
	if conjunct == nil {
		return false
	}
	if conjunct.HasIndexableConditions() {
		return true
	}
	if conjunct.OtherConditions == nil {
		return false
	}
	for _, expr := range conjunct.OtherConditions.Data() {
		switch e := unwrapParensExpr(expr).(type) {
		case *parser.IsNullExpr:
			if !e.Not && parser.ExtractColumnNameL(e.Expr) != "" {
				return true
			}
		case *parser.BinaryOperationExpr:
			if e.Op != parser.OpNullEQ {
				continue
			}
			lCol := parser.ExtractColumnNameL(e.L)
			rCol := parser.ExtractColumnNameL(e.R)
			var other parser.ExprNode
			switch {
			case lCol != "" && rCol == "":
				other = e.R
			case rCol != "" && lCol == "":
				other = e.L
			default:
				continue
			}
			if isNullValue(other) || parser.ExtractValueFromExpr(other) != nil || isParamMarkerExpr(other) {
				return true
			}
		}
	}
	return false
}

// Comparing a string key as a number cannot establish a B-tree key interval.
func numericComparisonOnStringKey(info *db.TableInfo, name string, value any) bool {
	switch value.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, *test_driver.MyDecimal:
		if info == nil {
			return false
		}
		column := info.GetColumn(name)
		return column != nil && (isStringCostType(column.DataType) || strings.EqualFold(column.DataType, db.ColDataTypeSet))
	default:
		return false
	}
}

func conjunctConditionsForColumn(conjunct *explain.Conjunct, tableL, columnL string,
	code explain.OpConditionCode) []*explain.OpCondition {
	if conjunct == nil || conjunct.OpConditions == nil {
		return nil
	}
	var exact, fallback []*explain.OpCondition
	for _, condition := range conjunct.OpConditions.Data() {
		if condition == nil || condition.Code != code || condition.ColumnL != columnL {
			continue
		}
		if tableL == "" || condition.RealTableL == tableL || condition.TableL == tableL {
			exact = append(exact, condition)
			continue
		}
		// A VirtualTable contains predicates scoped to one physical relation.
		// Keep a column-only fallback for aliases that were not resolved into
		// RealTableL by the parser/visitor.
		fallback = append(fallback, condition)
	}
	if len(exact) > 0 {
		return exact
	}
	return fallback
}

func histogramEqualityPrefixSelectivity(conjunct *explain.Conjunct, match *indexMatched,
	tableInfo *db.TableInfo) (float64, bool) {
	if conjunct == nil || match == nil || match.Index == nil || tableInfo == nil || match.MatchedPrefixLen <= 0 {
		return 0, false
	}
	if len(match.NullMatchedColumns) > 0 {
		return 0, false
	}
	selectivity := float64(1)
	matched := 0
	for i := 0; i < match.MatchedPrefixLen && i < len(match.Index.ColumnsL); i++ {
		column := match.Index.ColumnsL[i]
		var value any
		if conditions := indexableEqConditionsForColumn(conjunct, match.Index.TableL, column); len(conditions) > 0 && conditions[0].Value != nil {
			value = conditions[0].Value
		} else if val, ok := match.NullSafeEqValues[column]; ok && val != nil {
			value = val
		} else {
			return 0, false
		}
		columnSelectivity := getHistogramEqualitySelectivity(column, value, tableInfo)
		if columnSelectivity < 0 {
			return 0, false
		}
		selectivity *= columnSelectivity
		matched++
	}
	return math.Min(selectivity, 1), matched == match.MatchedPrefixLen
}

// prefixSelectivityWithNullMatches estimates prefix selectivity when at least one
// matched equality prefix column is bound via IS NULL or <=> NULL.
func prefixSelectivityWithNullMatches(conjunct *explain.Conjunct, match *indexMatched, tableInfo *db.TableInfo) float64 {
	return prefixSelectivityWithNullMatchesWithCache(conjunct, match, tableInfo, nil)
}

func prefixSelectivityWithNullMatchesWithCache(conjunct *explain.Conjunct, match *indexMatched, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	if match == nil || match.Index == nil || match.MatchedPrefixLen <= 0 {
		return 1.0
	}
	idx := match.Index
	selectivity := 1.0
	for i := 0; i < match.MatchedPrefixLen && i < len(idx.ColumnsL); i++ {
		colL := idx.ColumnsL[i]
		if match.NullMatchedColumns[colL] {
			selectivity *= estimateColumnNullSelectivity(colL, tableInfo)
			continue
		}
		if eqConds := indexableEqConditionsForColumn(conjunct, idx.TableL, colL); len(eqConds) > 0 {
			if eqConds[0].Value != nil {
				selectivity *= estimateEqualitySelectivityWithIndexWithCache(colL, eqConds[0].Value, tableInfo, cache)
			} else {
				selectivity *= estimateEqualitySelectivity57(colL, nil, tableInfo)
			}
			continue
		}
		if val, ok := match.NullSafeEqValues[colL]; ok && val != nil {
			selectivity *= estimateEqualitySelectivityWithIndexWithCache(colL, val, tableInfo, cache)
			continue
		}
		if inConds := conjunctConditionsForColumn(conjunct, idx.TableL, colL, explain.OpConditionCodeIn); len(inConds) > 0 {
			if expr, ok := inConds[0].Expr.(*parser.PatternInExpr); ok {
				selectivity *= estimateInSelectivityWithCache(expr, tableInfo, cache)
				continue
			}
		}
		selectivity *= estimateEqualitySelectivity57(colL, nil, tableInfo)
	}
	return math.Min(math.Max(selectivity, 0), 1.0)
}

func prefixTruncatedColumnSelectivityWithCache(conjunct *explain.Conjunct, match *indexMatched, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	if match == nil || match.Index == nil || match.PrefixTruncatedColumn == "" {
		return 1.0
	}
	colL := match.PrefixTruncatedColumn
	pos := match.TotalUsableColumns - 1
	stats := match.Index.GetStatistics()
	if stats != nil && pos >= 0 && pos < len(stats.PrefixCardinalities) && stats.PrefixCardinalities[pos] > 0 {
		if pos == 0 {
			sel := 1.0 / float64(stats.PrefixCardinalities[0])
			if inConds := conjunctConditionsForColumn(conjunct, match.Index.TableL, colL, explain.OpConditionCodeIn); len(inConds) > 0 {
				if vals, ok := inConds[0].Value.([]any); ok && len(vals) > 1 {
					sel *= float64(len(vals))
				}
			}
			return math.Min(math.Max(sel, 0), 1.0)
		}
		if stats.PrefixCardinalities[pos-1] > 0 && stats.PrefixCardinalities[pos] >= stats.PrefixCardinalities[pos-1] {
			sel := float64(stats.PrefixCardinalities[pos-1]) / float64(stats.PrefixCardinalities[pos])
			if inConds := conjunctConditionsForColumn(conjunct, match.Index.TableL, colL, explain.OpConditionCodeIn); len(inConds) > 0 {
				if vals, ok := inConds[0].Value.([]any); ok && len(vals) > 1 {
					sel *= float64(len(vals))
				}
			}
			return math.Min(math.Max(sel, 0), 1.0)
		}
	}
	if fullSel := fullColumnSelectivityForPrefixMatchWithCache(conjunct, match, tableInfo, cache); fullSel >= 0 {
		return fullSel
	}
	return estimateRangeSelectivityForIndexConjunctWithCache(conjunct, colL, tableInfo, match.Index, cache)
}

func fullColumnSelectivityForPrefixMatch(conjunct *explain.Conjunct, match *indexMatched, tableInfo *db.TableInfo) float64 {
	return fullColumnSelectivityForPrefixMatchWithCache(conjunct, match, tableInfo, nil)
}

func fullColumnSelectivityForPrefixMatchWithCache(conjunct *explain.Conjunct, match *indexMatched, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	if conjunct == nil || match == nil || match.Index == nil || match.PrefixTruncatedColumn == "" {
		return -1
	}
	colL := match.PrefixTruncatedColumn
	if eqConds := indexableEqConditionsForColumn(conjunct, match.Index.TableL, colL); len(eqConds) > 0 {
		if eqConds[0].Value != nil {
			return estimateEqualitySelectivityWithIndexWithCache(colL, eqConds[0].Value, tableInfo, cache)
		}
		return estimateEqualitySelectivity57(colL, nil, tableInfo)
	}
	if val, ok := match.NullSafeEqValues[colL]; ok && val != nil {
		return estimateEqualitySelectivityWithIndexWithCache(colL, val, tableInfo, cache)
	}
	if inConds := conjunctConditionsForColumn(conjunct, match.Index.TableL, colL, explain.OpConditionCodeIn); len(inConds) > 0 {
		if expr, ok := inConds[0].Expr.(*parser.PatternInExpr); ok {
			return estimateInSelectivityWithCache(expr, tableInfo, cache)
		}
	}
	return -1
}

// calculateIndexSelectivityWithMatch 计算索引能过滤的选择率
//
// 此函数只计算索引覆盖的条件的选择率，不包括索引无法利用的条件。
// 返回值用于估算索引扫描的行数，进而计算回表成本。
//
// 估算优先级（按准确度从高到低）：
// 1. Index Dive - 使用采样数据统计具体值的匹配比例（最准确）
// 2. 基数估算 - 使用 1/PrefixCardinality（假设均匀分布）
func calculateIndexSelectivityForConjunct(conjunct *explain.Conjunct, match *indexMatched,
	tableInfo *db.TableInfo) float64 {
	return calculateIndexSelectivityForConjunctWithCache(conjunct, match, tableInfo, nil)
}

func calculateIndexSelectivityForConjunctWithCache(conjunct *explain.Conjunct, match *indexMatched,
	tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	if match == nil {
		return 1.0
	}

	// 情况1：没有等值前缀，但有范围或前缀截断条件在第一列
	// 例如：WHERE age > 80（索引在 age 上）或前缀索引 name(4) 上 name = 'alice_smith'
	if match.MatchedPrefixLen == 0 {
		if match.PrefixTruncatedColumn != "" && match.PrefixTruncatedColumn == match.RangeColumn {
			return prefixTruncatedColumnSelectivityWithCache(conjunct, match, tableInfo, cache)
		}
		if match.HashRange() {
			// 只有范围条件，使用范围 selectivity
			return estimateRangeSelectivityForIndexConjunctWithCache(conjunct, match.RangeColumn, tableInfo, match.Index, cache)
		}
		// 没有任何可用条件
		return 1.0
	}

	// 情况2：有等值/IN/IS NULL 前缀
	idx := match.Index
	stats := idx.GetStatistics()
	if len(match.NullMatchedColumns) > 0 {
		selectivity := prefixSelectivityWithNullMatchesWithCache(conjunct, match, tableInfo, cache)
		if match.PrefixTruncatedColumn != "" && match.PrefixTruncatedColumn == match.RangeColumn {
			selectivity *= prefixTruncatedColumnSelectivityWithCache(conjunct, match, tableInfo, cache)
		} else if match.HashRange() {
			selectivity *= estimateRangeSelectivityForIndexConjunctWithCache(conjunct, match.RangeColumn, tableInfo, match.Index, cache)
		}
		return math.Min(math.Max(selectivity, 0), 1.0)
	}
	if stats == nil {
		return COND_FILTER_EQUALITY
	}

	var selectivity float64
	usedHypotheticalEquality := false

	// 先估算等值条件

	// A hypothetical index has no B-tree yet, so sampled rows cannot reproduce
	// records_in_range(). Use predicted records-per-key for the equality prefix
	// (including MySQL's conservative low-cardinality adjustment), then apply
	// the sampled range fraction below. This is especially important for
	// (low-cardinality equality, range) indexes, where physical index dives are
	// commonly more conservative than a direct table-page sample.
	if hypotheticalSel, ok := hypotheticalEqualityPrefixSelectivityForTable(match, tableInfo); ok {
		selectivity = hypotheticalSel
		usedHypotheticalEquality = true
	} else if indexDiveSel := indexDiveEqualForConjunctWithCache(conjunct, match, tableInfo, cache); indexDiveSel > 0 {
		selectivity = indexDiveSel
	} else if histogramSel, ok := histogramEqualityPrefixSelectivity(conjunct, match, tableInfo); ok {
		selectivity = histogramSel
	} else {
		// Fallback: 使用前缀基数计算 selectivity
		prefixIdx := match.MatchedPrefixLen - 1
		if prefixIdx < len(stats.PrefixCardinalities) && stats.PrefixCardinalities[prefixIdx] > 0 {
			selectivity = 1.0 / float64(stats.PrefixCardinalities[prefixIdx])
		} else if stats.Cardinality > 0 {
			// 回退到完整索引基数
			selectivity = 1.0 / float64(stats.Cardinality)
		} else {
			selectivity = COND_FILTER_EQUALITY
		}

		// IN 条件的选择率调整：乘以 IN 展开后的范围数
		// 例如：status IN (0, 1) 等价于 2 个独立的等值查询
		// 每个等值查询返回 1/cardinality 的行，2 个查询合并返回 2/cardinality 的行
		if match.InConditionRanges > 1 {
			selectivity *= float64(match.InConditionRanges)
		}
	}

	// 再估算范围条件

	// 如果有范围条件在等值前缀之后的下一列，乘以范围 selectivity
	if match.PrefixTruncatedColumn != "" && match.PrefixTruncatedColumn == match.RangeColumn {
		selectivity *= prefixTruncatedColumnSelectivityWithCache(conjunct, match, tableInfo, cache)
	} else if match.HashRange() {
		// A future B-tree has no endpoint pages for a LIKE suffix. MySQL's
		// estimate is then dominated by the sampled records-per-key of the
		// equality prefix, rather than exact column min/max interpolation.
		likeRange := len(conjunctConditionsForColumn(conjunct, match.Index.TableL,
			match.RangeColumn, explain.OpConditionCodeLike)) > 0
		if !usedHypotheticalEquality || !likeRange {
			rangeSel := estimateRangeSelectivityForIndexConjunctWithCache(conjunct, match.RangeColumn, tableInfo, match.Index, cache)
			selectivity *= rangeSel
		}
	}

	return math.Min(selectivity, 1.0)
}

func hypotheticalEqualityPrefixSelectivity(match *indexMatched) (float64, bool) {
	return hypotheticalEqualityPrefixSelectivityForTable(match, nil)
}

func hypotheticalEqualityPrefixSelectivityForTable(match *indexMatched, tableInfo *db.TableInfo) (float64, bool) {
	if match == nil || match.Index == nil || match.Index.Exist || match.MatchedPrefixLen <= 0 {
		return 0, false
	}
	stats := match.Index.GetStatistics()
	if stats == nil {
		return 0, false
	}
	prefix := match.MatchedPrefixLen - 1
	cardinality := int64(0)
	if prefix < len(stats.PrefixCardinalities) {
		cardinality = stats.PrefixCardinalities[prefix]
	} else {
		cardinality = stats.Cardinality
	}
	if cardinality <= 0 {
		return 0, false
	}
	if match.MatchedPrefixLen == 1 && tableInfo != nil && len(match.Index.ColumnsL) > 0 {
		if column := tableInfo.GetColumnStats(match.Index.ColumnsL[0]); column != nil &&
			column.DistinctCount > cardinality {
			// Page samples can miss low-frequency enum values and understate the
			// first-key NDV of an index that does not exist yet. Column statistics
			// provide a stable lower bound for predicted records-per-key.
			cardinality = column.DistinctCount
		}
		if match.HashRange() && cardinality < 5 {
			leading := tableInfo.GetColumnStats(match.Index.ColumnsL[0])
			rangeColumn := tableInfo.GetColumnStats(match.RangeColumn)
			if leading != nil && rangeColumn != nil && isStringCostType(leading.DataType) &&
				isNumericCostType(rangeColumn.DataType) {
				// A sampled enum-like status prefix followed by a numeric range is
				// especially prone to missing one or two status values. MySQL's
				// records-per-key estimate for the future index is more stable with
				// a five-value lower bound in this common status/amount shape.
				cardinality = 5
			}
		}
	}
	selectivity := 1 / float64(cardinality)
	applyLowCardinalityAdjustment := true
	if match.HashRange() && tableInfo != nil {
		if column := tableInfo.GetColumnStats(match.RangeColumn); column != nil {
			dataType := strings.ToLower(column.DataType)
			applyLowCardinalityAdjustment = strings.Contains(dataType, "date") ||
				strings.Contains(dataType, "time") || strings.Contains(dataType, "year") ||
				strings.Contains(dataType, "char") || strings.Contains(dataType, "text") ||
				strings.Contains(dataType, "string")
		}
	}
	if match.MatchedPrefixLen == 1 && applyLowCardinalityAdjustment {
		switch {
		case cardinality <= 3:
			selectivity *= 1.5
		case cardinality <= 5:
			// MySQL's sampled records-per-key estimate is conservative for
			// very low-cardinality prefixes, but a full 2x correction is a
			// little too high for the common four/five-value case.
			selectivity *= 1.9
		case cardinality <= 10:
			selectivity *= 1.5
		}
	}
	if match.InConditionRanges > 1 {
		selectivity *= float64(match.InConditionRanges)
	}
	return math.Min(selectivity, 1), true
}

func isStringCostType(dataType string) bool {
	dataType = strings.ToLower(dataType)
	return strings.Contains(dataType, "char") || strings.Contains(dataType, "text") ||
		strings.Contains(dataType, "string") || strings.Contains(dataType, "enum")
}

func isNumericCostType(dataType string) bool {
	dataType = strings.ToLower(dataType)
	return strings.Contains(dataType, "int") || strings.Contains(dataType, "decimal") ||
		strings.Contains(dataType, "numeric") || strings.Contains(dataType, "float") ||
		strings.Contains(dataType, "double")
}

// indexDiveForPrefixMatch 使用 Index Dive 估算选择率，只看等值操作的条件
//
// MySQL Index Dive 行为：
// - 对于等值条件，MySQL 会探测 B+tree 来统计匹配的行数
// - 比使用 1/cardinality 更准确，尤其是数据分布不均匀时
//
// 实现方式：
// - 使用 PageSamples 中的采样数据
// - 统计满足所有前缀等值条件的行数比例
// - 外推到全表
//
// 返回值：
// - > 0: Index Dive 成功，返回选择率
// - <= 0: Index Dive 失败（无采样数据等），调用者应使用基数估算
func indexDiveEqualForConjunct(conjunct *explain.Conjunct, match *indexMatched,
	tableInfo *db.TableInfo) float64 {
	return indexDiveEqualForConjunctWithCache(conjunct, match, tableInfo, nil)
}

func indexDiveEqualForConjunctWithCache(conjunct *explain.Conjunct, match *indexMatched,
	tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	if conjunct == nil || match == nil || tableInfo == nil ||
		match.MatchedPrefixLen == 0 ||
		!tableInfo.HasPageSamples() {
		return 0
	}

	idx := match.Index
	if idx == nil || len(idx.ColumnsL) == 0 {
		return 0
	}

	indexTableL := idx.TableL

	estimator := db.NewIndexDiveEstimatorWithCache(tableInfo, cache)
	// 使用乘法组合多列的选择率：P(A AND B) = P(A) * P(B)（假设独立）
	selectivity := float64(1.0)
	matchedCols := 0

	for i := 0; i < match.MatchedPrefixLen; i++ {
		colL := idx.ColumnsL[i]
		if match.NullMatchedColumns[colL] {
			continue
		}

		// 检查等值条件
		eqConds := indexableEqConditionsForColumn(conjunct, indexTableL, colL)
		if len(eqConds) > 0 {
			var seenEqValues []any
			for _, cond := range eqConds {
				if cond == nil || cond.Value == nil {
					continue
				}
				duplicate := false
				for _, prev := range seenEqValues {
					if compareValues(cond.Value, prev) == 0 {
						duplicate = true
						break
					}
				}
				if duplicate {
					continue
				}
				seenEqValues = append(seenEqValues, cond.Value)
				dive := estimator.EstimateEqualityRows(colL, cond.Value)
				if dive.Selectivity > 0 {
					selectivity *= dive.Selectivity
					matchedCols++
				}
			}
			continue
		}

		if val, ok := match.NullSafeEqValues[colL]; ok && val != nil {
			dive := estimator.EstimateEqualityRows(colL, val)
			if dive.Selectivity > 0 {
				selectivity *= dive.Selectivity
				matchedCols++
			}
			continue
		}

		inConds := conjunctConditionsForColumn(conjunct, indexTableL, colL, explain.OpConditionCodeIn)
		if len(inConds) > 0 {
			for _, cond := range inConds {
				if cond != nil && cond.Value != nil {
					inVals, ok := cond.Value.([]any)
					if ok && len(inVals) > 0 {
						dive := estimator.EstimateInListRows(colL, inVals)
						if dive.Selectivity > 0 {
							selectivity *= dive.Selectivity
							matchedCols++
						}
					}
				}
			}
			continue
		}

		// 该列没有条件值，无法进行 index dive
		break
	}

	// 如果没有任何列成功进行 index dive，返回 0 让调用者 fallback 到基数估算
	if matchedCols == 0 {
		return 0
	}

	return math.Min(selectivity, 1.0)
}

// calculateConjunctSelectivityNoIndex 在没有索引的情况下计算 selectivity
func calculateConjunctSelectivityNoIndex(conjunct *explain.Conjunct, tableInfo *db.TableInfo) float64 {
	return calculateConjunctSelectivityNoIndexWithCache(conjunct, tableInfo, nil)
}

func calculateConjunctSelectivityNoIndexWithCache(conjunct *explain.Conjunct, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	if conjunct == nil {
		return 1.0
	}

	selectivity := 1.0
	evaluatedExprs := make(map[parser.ExprNode]struct{})
	seenEqByCol := make(map[string][]any)

	for _, cond := range conjunct.OpConditions.Data() {
		if cond == nil || cond.Expr == nil {
			continue
		}
		if _, evaluated := evaluatedExprs[cond.Expr]; evaluated {
			continue
		}
		evaluatedExprs[cond.Expr] = struct{}{}
		switch cond.Code {
		case explain.OpConditionCodeEq:
			if cond.Value == nil {
				selectivity *= estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
				continue
			}
			duplicate := false
			for _, prev := range seenEqByCol[cond.ColumnL] {
				if compareValues(cond.Value, prev) == 0 {
					duplicate = true
					break
				}
			}
			if duplicate {
				continue
			}
			seenEqByCol[cond.ColumnL] = append(seenEqByCol[cond.ColumnL], cond.Value)
			colSel := estimateEqualitySelectivityWithIndexWithCache(cond.ColumnL, cond.Value, tableInfo, cache)
			selectivity *= colSel
		case explain.OpConditionCodeRange:
			rangeSel := estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
			selectivity *= rangeSel
		case explain.OpConditionCodeIn:
			if inExpr, ok := cond.Expr.(*parser.PatternInExpr); ok {
				selectivity *= estimateInSelectivityWithCache(inExpr, tableInfo, cache)
			} else {
				selectivity *= estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
			}
		case explain.OpConditionCodeLike:
			if likeExpr, ok := cond.Value.(*parser.PatternLikeOrIlikeExpr); ok {
				selectivity *= estimateLikeSelectivity(likeExpr, tableInfo)
			} else if likeExpr, ok := cond.Expr.(*parser.PatternLikeOrIlikeExpr); ok {
				selectivity *= estimateLikeSelectivity(likeExpr, tableInfo)
			} else {
				selectivity *= estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
			}
		default:
			otherSel := estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
			selectivity *= otherSel
		}
	}

	// 其他条件
	for _, otherExpr := range conjunct.OtherConditions.Data() {
		otherSel := estimateExprTreeSelectivityWithCache(otherExpr, tableInfo, cache)
		selectivity *= otherSel
	}

	return math.Max(math.Min(selectivity, 1.0), 0)
}

// estimateColumnConditionSelectivity 估算某列上条件的 selectivity
func estimateRangeSelectivityForConjunct(conjunct *explain.Conjunct, colL string, tableInfo *db.TableInfo) float64 {
	return estimateRangeSelectivityForIndexConjunctWithCache(conjunct, colL, tableInfo, nil, nil)
}

func estimateRangeSelectivityForConjunctWithCache(conjunct *explain.Conjunct, colL string, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	return estimateRangeSelectivityForIndexConjunctWithCache(conjunct, colL, tableInfo, nil, cache)
}

func estimateRangeSelectivityForIndexConjunct(conjunct *explain.Conjunct, colL string,
	tableInfo *db.TableInfo, index *db.VirtualIndex) float64 {
	return estimateRangeSelectivityForIndexConjunctWithCache(conjunct, colL, tableInfo, index, nil)
}

func estimateRangeSelectivityForIndexConjunctWithCache(conjunct *explain.Conjunct, colL string,
	tableInfo *db.TableInfo, index *db.VirtualIndex, cache *db.SampleMatchCache) float64 {
	tableNameL := tableInfo.GetTableNameL()

	// 检查范围条件
	rangeConds := conjunctConditionsForColumn(conjunct, tableNameL, colL, explain.OpConditionCodeRange)
	if len(rangeConds) > 0 {
		var lower, upper any
		includeLower, includeUpper := false, false
		for _, cond := range rangeConds {
			if cond == nil {
				continue
			}
			condLower, condUpper, condIncludeLower, condIncludeUpper := rangeBoundsForOpCondition(cond, colL)
			if condLower != nil && (lower == nil || compareValues(condLower, lower) > 0) {
				lower, includeLower = condLower, condIncludeLower
			} else if condLower != nil && compareValues(condLower, lower) == 0 {
				// Equal endpoints intersect: an exclusive bound always wins.
				includeLower = includeLower && condIncludeLower
			}
			if condUpper != nil && (upper == nil || compareValues(condUpper, upper) < 0) {
				upper, includeUpper = condUpper, condIncludeUpper
			} else if condUpper != nil && compareValues(condUpper, upper) == 0 {
				includeUpper = includeUpper && condIncludeUpper
			}
		}
		if (index == nil || index.Exist) && (lower != nil || upper != nil) {
			dive := db.NewIndexDiveEstimatorWithCache(tableInfo, cache).EstimateRangeRows(colL, lower, upper, includeLower, includeUpper)
			if dive.UsedIndexDive {
				return dive.Selectivity
			}
		}
		if lower != nil || upper != nil {
			if index != nil && !index.Exist {
				// A hypothetical B-tree has no endpoint pages to dive. Min/max
				// interpolation is a stable approximation of endpoint position;
				// sampled column histograms can vary substantially between the
				// before/after collection phases and are not index statistics.
				if column := tableInfo.GetColumnStats(colL); column != nil && column.MinValue != nil && column.MaxValue != nil {
					if selectivity := estimateRangeWithMinMax(lower, upper, column.MinValue, column.MaxValue); selectivity >= 0 {
						return rangeSelectivityWithEndpoints(selectivity, lower, upper, includeLower, includeUpper, column)
					}
				}
			}
			if selectivity := getHistogramRangeSelectivity(colL, lower, upper, includeLower, includeUpper, tableInfo); selectivity >= 0 {
				return selectivity
			}
			if column := tableInfo.GetColumnStats(colL); column != nil && column.MinValue != nil && column.MaxValue != nil {
				if selectivity := estimateRangeWithMinMax(lower, upper, column.MinValue, column.MaxValue); selectivity >= 0 {
					return rangeSelectivityWithEndpoints(selectivity, lower, upper, includeLower, includeUpper, column)
				}
			}
		}
		selectivity := 1.0
		evaluatedExprs := make(map[parser.ExprNode]struct{})
		for _, cond := range rangeConds {
			if cond.Expr != nil {
				// BETWEEN is represented by two range conditions (>= and <=)
				// that point to the same AST expression. Evaluate that expression
				// once instead of squaring its selectivity.
				if _, evaluated := evaluatedExprs[cond.Expr]; evaluated {
					continue
				}
				evaluatedExprs[cond.Expr] = struct{}{}
				// @TODO 有的算子已经下沉了，这里还在用Expr计算，
				selectivity *= estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
			}
		}
		return selectivity
	}

	// 检查 IN 条件
	inConds := conjunctConditionsForColumn(conjunct, tableNameL, colL, explain.OpConditionCodeIn)
	if len(inConds) > 0 {
		selectivity := 1.0
		for _, inCond := range inConds {
			if inExpr, ok := inCond.Expr.(*parser.PatternInExpr); ok {
				selectivity *= estimateInSelectivityWithCache(inExpr, tableInfo, cache)
			} else if inCond.Expr != nil {
				selectivity *= estimateExprTreeSelectivityWithCache(inCond.Expr, tableInfo, cache)
			}
		}
		return selectivity
	}

	// 检查 LIKE 条件
	likes := conjunctConditionsForColumn(conjunct, tableNameL, colL, explain.OpConditionCodeLike)
	if len(likes) > 0 {
		selectivity := 1.0
		for _, likeCond := range likes {
			if likeExpr, ok := likeCond.Expr.(*parser.PatternLikeOrIlikeExpr); ok {
				selectivity *= estimateLikeSelectivity(likeExpr, tableInfo)
			} else if likeExpr, ok := likeCond.Value.(*parser.PatternLikeOrIlikeExpr); ok {
				selectivity *= estimateLikeSelectivity(likeExpr, tableInfo)
			} else if likeCond.Expr != nil {
				selectivity *= estimateExprTreeSelectivityWithCache(likeCond.Expr, tableInfo, cache)
			}
		}
		return selectivity
	}

	return 1.0
}

func rangeBoundsForOpCondition(condition *explain.OpCondition, column string) (any, any, bool, bool) {
	if condition == nil {
		return nil, nil, false, false
	}
	if condition.Value == nil {
		return getRangeBounds(condition.Expr, column)
	}
	op := condition.Op
	if binary, ok := condition.Expr.(*parser.BinaryOperationExpr); ok &&
		extractColumnNameL(binary.R) == column && extractColumnNameL(binary.L) != column {
		switch op {
		case parser.OpGT:
			op = parser.OpLT
		case parser.OpGE:
			op = parser.OpLE
		case parser.OpLT:
			op = parser.OpGT
		case parser.OpLE:
			op = parser.OpGE
		}
	}
	switch op {
	case parser.OpGT:
		return condition.Value, nil, false, false
	case parser.OpGE:
		return condition.Value, nil, true, false
	case parser.OpLT:
		return nil, condition.Value, false, false
	case parser.OpLE:
		return nil, condition.Value, false, true
	default:
		return getRangeBounds(condition.Expr, column)
	}
}

func rangeSelectivityWithEndpoints(selectivity float64, lower, upper any, includeLower, includeUpper bool,
	column *db.ColumnStats) float64 {
	if column == nil || column.DistinctCount <= 0 {
		return clampSelectivity(selectivity)
	}
	endpoint := 1 / float64(column.DistinctCount)
	if includeLower && lower != nil && compareValues(lower, column.MinValue) >= 0 && compareValues(lower, column.MaxValue) <= 0 {
		selectivity += endpoint
	}
	if includeUpper && upper != nil && compareValues(upper, column.MinValue) >= 0 && compareValues(upper, column.MaxValue) <= 0 {
		selectivity += endpoint
	}
	return math.Min(math.Max(selectivity, 0), 1)
}

// calculateUnmatchedConditionsSelectivity 计算索引未覆盖的条件的 selectivity
func calculateUnmatchedConditionsSelectivity(
	conjunct *explain.Conjunct,
	match *indexMatched,
	tableInfo *db.TableInfo,
) float64 {
	return calculateUnmatchedConditionsSelectivityWithCache(conjunct, match, tableInfo, nil)
}

func calculateUnmatchedConditionsSelectivityWithCache(
	conjunct *explain.Conjunct,
	match *indexMatched,
	tableInfo *db.TableInfo,
	cache *db.SampleMatchCache,
) float64 {
	selectivity := 1.0
	evaluatedExprs := make(map[parser.ExprNode]struct{})
	seenEqByCol := make(map[string][]any)

	// 收集已匹配的列
	matchedCols := make(map[string]bool)
	for _, col := range match.GetUsableColumns() {
		matchedCols[col] = true
	}

	for _, cond := range conjunct.OpConditions.Data() {
		if cond == nil || cond.Expr == nil {
			continue
		}
		if matchedCols[cond.ColumnL] && opConditionConsumedByMatch(cond) {
			continue
		}
		if _, evaluated := evaluatedExprs[cond.Expr]; evaluated {
			continue
		}
		evaluatedExprs[cond.Expr] = struct{}{}
		switch cond.Code {
		case explain.OpConditionCodeEq:
			if cond.Value == nil {
				selectivity *= estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
				continue
			}
			duplicate := false
			for _, prev := range seenEqByCol[cond.ColumnL] {
				if compareValues(cond.Value, prev) == 0 {
					duplicate = true
					break
				}
			}
			if duplicate {
				continue
			}
			seenEqByCol[cond.ColumnL] = append(seenEqByCol[cond.ColumnL], cond.Value)
			colSel := estimateEqualitySelectivityWithIndexWithCache(cond.ColumnL, cond.Value, tableInfo, cache)
			selectivity *= colSel
		case explain.OpConditionCodeRange:
			// A predicate that is not usable by a hypothetical index is
			// priced through condition_fanout_filter. MySQL applies its fixed
			// range default here, not an exact min/max interpolation.
			stats := tableInfo
			if match.Index != nil && !match.Index.Exist {
				stats = nil
			}
			rangeSel := estimateExprTreeSelectivityWithCache(cond.Expr, stats, cache)
			selectivity *= rangeSel
		case explain.OpConditionCodeIn:
			if inExpr, ok := cond.Expr.(*parser.PatternInExpr); ok {
				selectivity *= estimateInSelectivityWithCache(inExpr, tableInfo, cache)
			} else {
				selectivity *= estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
			}
		case explain.OpConditionCodeLike:
			if likeExpr, ok := cond.Value.(*parser.PatternLikeOrIlikeExpr); ok {
				selectivity *= estimateLikeSelectivity(likeExpr, tableInfo)
			} else if likeExpr, ok := cond.Expr.(*parser.PatternLikeOrIlikeExpr); ok {
				selectivity *= estimateLikeSelectivity(likeExpr, tableInfo)
			} else {
				selectivity *= estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
			}
		default:
			otherSel := estimateExprTreeSelectivityWithCache(cond.Expr, tableInfo, cache)
			selectivity *= otherSel
		}
	}

	// 其他条件（跳过已被索引匹配的 IS NULL / <=> 条件）
	for _, otherExpr := range conjunct.OtherConditions.Data() {
		if match.MatchedOtherExprs[otherExpr] {
			continue
		}
		otherSel := estimateExprTreeSelectivityWithCache(otherExpr, tableInfo, cache)
		selectivity *= otherSel
	}

	return selectivity
}

func opConditionConsumedByMatch(cond *explain.OpCondition) bool {
	if cond == nil {
		return false
	}
	switch cond.Code {
	case explain.OpConditionCodeEq:
		return eqConditionIsIndexable(cond, cond.ColumnL)
	case explain.OpConditionCodeRange:
		return rangeConditionIsIndexable(cond, cond.ColumnL)
	default:
		return true
	}
}
