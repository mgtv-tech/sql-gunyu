package cost

import (
	"math"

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
}

// evaluateConjunctIndexAccess 评估单个 Conjunct 的最佳索引访问方式
//
// 算法：
// 1. 遍历所有候选索引
// 2. 对每个索引，检测 Conjunct 是否匹配
// 3. 选择 selectivity 最低（过滤效果最好）的索引
// 4. 计算该索引的访问成本
func evaluateConjunctIndexAccess(ctx *CostContext, conjunct *explain.Conjunct,
	indexes []*db.VirtualIndex, tableInfo *db.TableInfo) *ConjunctCostResult {
	if conjunct == nil || len(indexes) == 0 || tableInfo == nil {
		return &ConjunctCostResult{
			Conjunct:         conjunct,
			CanUseIndex:      false,
			FinalSelectivity: 1.0,
		}
	}

	// 如果没有可索引的条件，直接返回
	if !conjunct.HasIndexableConditions() {
		selectivity := calculateConjunctSelectivityNoIndex(conjunct, tableInfo)
		return &ConjunctCostResult{
			Conjunct:         conjunct,
			CanUseIndex:      false,
			FinalSelectivity: selectivity,
		}
	}

	var bestResult *ConjunctCostResult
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
		indexSelectivity := calculateIndexSelectivityForConjunct(conjunct, match, tableInfo)

		// 选择性太差的索引不使用（基于索引选择率判断）
		if (index.Exist && indexSelectivity > 0.5) || (!index.Exist && indexSelectivity > 0.8) {
			continue
		}

		// 计算最终选择率（包括索引无法覆盖的条件）
		filterSelectivity := calculateUnmatchedConditionsSelectivity(conjunct, match, tableInfo)
		finalSelectivity := math.Min(indexSelectivity*filterSelectivity, 1.0)

		// 判断是否为等值查询
		isEquality := match.MatchedPrefixLen > 0 && !match.HashRange()

		if bestResult == nil || finalSelectivity < bestResult.FinalSelectivity {
			bestResult = &ConjunctCostResult{
				Conjunct:         conjunct,
				BestIndex:        &IndexCandidate{Index: index, Selectivity: indexSelectivity, IsEquality: isEquality},
				IndexMatch:       match,
				FinalSelectivity: finalSelectivity,
				CanUseIndex:      true,
				AccessMethod:     AccessMethodIndexRangeScan,
				IsEquality:       isEquality,
			}
		}
	}

	// 如果没有找到合适的索引
	if bestResult == nil {
		selectivity := calculateConjunctSelectivityNoIndex(conjunct, tableInfo)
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
	bestResult.Cost = estimateSingleIndexCost80(
		ctx,
		bestResult.BestIndex.Index,
		tableInfo,
		bestResult.BestIndex.Selectivity, // 索引选择率
		indexRows,                        // 索引扫描行数
		bestResult.IsEquality,
		inRanges, // IN 展开的范围数
	)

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

	return bestResult
}

// MaxInValuesForIndexDive MySQL 默认 eq_range_index_dive_limit = 200
// 超过此数量的 IN 值将不再展开，而是视为范围条件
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
	// 检查连续的前缀列是否有等值或 IN 条件
	for i, colL := range index.ColumnsL {

		// 1. 检查等值条件
		eqConds := conjunct.GetEqCondsByCol(indexTableL, colL)
		if len(eqConds) > 0 {
			for _, cond := range eqConds {
				// 验证表名匹配（多表查询）
				if cond.RealTableL != "" && cond.RealTableL != index.TableL {
					match.TotalUsableColumns = match.MatchedPrefixLen
					continue
				}
				match.MatchedPrefixLen = i + 1
				break
			}
			continue
		}

		// 2. 检查 IN 条件
		inConds := conjunct.GetInCondsByCol(indexTableL, colL)
		if len(inConds) > 0 {
			for _, cond := range inConds {
				if cond.Value == nil {
					continue
				}
				inVals, ok := cond.Value.([]any)
				if ok && len(inVals) > 0 {
					if len(inVals) > 0 && len(inVals) <= MaxInValuesForIndexDive {
						// IN 条件可以展开，作为等值前缀继续
						match.MatchedPrefixLen = i + 1
						match.InConditionColumns = append(match.InConditionColumns, colL)
						match.InConditionRanges *= len(inVals)
						break
					}
					// IN 值太多，退化为范围条件
					match.RangeColumn = colL
					match.TotalUsableColumns = match.MatchedPrefixLen + 1
				}
			}
			break
		}

		// 3. 检查范围条件（BETWEEN, >, < 等）
		if conds := conjunct.GetRangeCondsByCol(indexTableL, colL); len(conds) > 0 {
			match.RangeColumn = colL
			match.TotalUsableColumns = match.MatchedPrefixLen + 1
			break // 范围条件后的列无法使用索引
		}

		// 4. 检查 LIKE 条件（前缀匹配）
		if conds := conjunct.GetLikeCondsByCol(indexTableL, colL); len(conds) > 0 {
			match.RangeColumn = colL
			match.TotalUsableColumns = match.MatchedPrefixLen + 1
			break
		}

		// 5. 没有匹配的条件，结束
		match.TotalUsableColumns = match.MatchedPrefixLen
		break
	}

	// 确保 TotalUsableColumns 有值
	if match.TotalUsableColumns == 0 {
		match.TotalUsableColumns = match.MatchedPrefixLen
	}
	return match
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
	if match == nil {
		return 1.0
	}

	// 情况1：没有等值前缀，但有范围条件在第一列
	// 例如：WHERE age > 80（索引在 age 上）
	if match.MatchedPrefixLen == 0 {
		if match.HashRange() {
			// 只有范围条件，使用范围 selectivity
			return estimateRangeSelectivityForConjunct(conjunct, match.RangeColumn, tableInfo)
		}
		// 没有任何可用条件
		return 1.0
	}

	// 情况2：有等值/IN 前缀
	idx := match.Index
	stats := idx.GetStatistics()
	if stats == nil {
		return COND_FILTER_EQUALITY
	}

	var selectivity float64

	// 先估算等值条件

	// 优先使用 Index Dive 估算选择率
	// Index Dive 使用采样数据统计具体值的匹配比例，比基数估算更准确
	if indexDiveSel := indexDiveEqualForConjunct(conjunct, match, tableInfo); indexDiveSel > 0 {
		selectivity = indexDiveSel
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
	if match.HashRange() {
		rangeSel := estimateRangeSelectivityForConjunct(conjunct, match.RangeColumn, tableInfo)
		selectivity *= rangeSel
	}

	return math.Min(selectivity, 1.0)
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
	if conjunct == nil || match == nil || tableInfo == nil ||
		match.MatchedPrefixLen == 0 ||
		len(tableInfo.GetStats().GetPageSamples()) == 0 {
		return 0
	}

	idx := match.Index
	if idx == nil || len(idx.ColumnsL) == 0 {
		return 0
	}

	indexTableL := idx.TableL

	estimator := db.NewIndexDiveEstimator(tableInfo)
	// 使用乘法组合多列的选择率：P(A AND B) = P(A) * P(B)（假设独立）
	selectivity := float64(1.0)
	matchedCols := 0

	for i := 0; i < match.MatchedPrefixLen; i++ {
		colL := idx.ColumnsL[i]

		// 检查等值条件
		eqConds := conjunct.GetEqCondsByCol(indexTableL, colL)
		if len(eqConds) > 0 {
			for _, cond := range eqConds {
				if cond != nil && cond.Value != nil {
					dive := estimator.EstimateEqualityRows(colL, cond.Value)
					if dive.Selectivity > 0 {
						selectivity *= dive.Selectivity
						matchedCols++
					}
				}
			}
			continue
		}

		inConds := conjunct.GetInCondsByCol(indexTableL, colL)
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
	if conjunct == nil {
		return 1.0
	}

	selectivity := 1.0

	for _, cond := range conjunct.OpConditions.Data() {
		switch cond.Code {
		case explain.OpConditionCodeEq:
			colSel := estimateEqualitySelectivityWithIndex(cond.ColumnL, cond.Value, tableInfo)
			selectivity *= colSel
		case explain.OpConditionCodeRange:
			rangeSel := estimateExprTreeSelectivity(cond.Expr, tableInfo)
			selectivity *= rangeSel
		case explain.OpConditionCodeIn:
			inSel := estimateInSelectivity(cond.Expr.(*parser.PatternInExpr), tableInfo)
			selectivity *= inSel
		case explain.OpConditionCodeLike:
			likeSel := estimateLikeSelectivity(cond.Value.(*parser.PatternLikeOrIlikeExpr), tableInfo)
			selectivity *= likeSel
		default:
			otherSel := estimateExprTreeSelectivity(cond.Expr, tableInfo)
			selectivity *= otherSel
		}
	}

	// 其他条件
	for _, otherExpr := range conjunct.OtherConditions.Data() {
		otherSel := estimateExprTreeSelectivity(otherExpr, tableInfo)
		selectivity *= otherSel
	}

	return math.Max(math.Min(selectivity, 1.0), 0)
}

// estimateColumnConditionSelectivity 估算某列上条件的 selectivity
func estimateRangeSelectivityForConjunct(conjunct *explain.Conjunct, colL string, tableInfo *db.TableInfo) float64 {
	tableNameL := tableInfo.GetTableNameL()

	// 检查范围条件
	rangeConds := conjunct.GetRangeCondsByCol(tableNameL, colL)
	if len(rangeConds) > 0 {
		selectivity := 1.0
		for _, cond := range rangeConds {
			if cond.Expr != nil {
				// @TODO 有的算子已经下沉了，这里还在用Expr计算，
				selectivity *= estimateExprTreeSelectivity(cond.Expr, tableInfo)
			}
		}
		return selectivity
	}

	// 检查 IN 条件
	inConds := conjunct.GetInCondsByCol(tableNameL, colL)
	if len(inConds) > 0 {
		selectivity := 1.0
		for _, inCond := range inConds {
			if inCond.Expr != nil {
				selectivity *= estimateInSelectivity(inCond.Expr.(*parser.PatternInExpr), tableInfo)
			}
		}
		return selectivity
	}

	// 检查 LIKE 条件
	likes := conjunct.GetLikeCondsByCol(tableNameL, colL)
	if len(likes) > 0 {
		selectivity := 1.0
		for _, likeCond := range likes {
			if likeCond.Expr != nil {
				selectivity *= estimateLikeSelectivity(likeCond.Expr.(*parser.PatternLikeOrIlikeExpr), tableInfo)
			}
		}
		return selectivity
	}

	return 1.0
}

// calculateUnmatchedConditionsSelectivity 计算索引未覆盖的条件的 selectivity
func calculateUnmatchedConditionsSelectivity(
	conjunct *explain.Conjunct,
	match *indexMatched,
	tableInfo *db.TableInfo,
) float64 {
	selectivity := 1.0

	// 收集已匹配的列
	matchedCols := make(map[string]bool)
	for _, col := range match.GetUsableColumns() {
		matchedCols[col] = true
	}

	for _, cond := range conjunct.OpConditions.Data() {
		if !matchedCols[cond.ColumnL] && cond.Expr != nil {
			switch cond.Code {
			case explain.OpConditionCodeEq:
				colSel := estimateEqualitySelectivityWithIndex(cond.ColumnL, cond.Value, tableInfo)
				selectivity *= colSel
			case explain.OpConditionCodeRange:
				rangeSel := estimateExprTreeSelectivity(cond.Expr, tableInfo)
				selectivity *= rangeSel
			case explain.OpConditionCodeIn:
				inSel := estimateInSelectivity(cond.Expr.(*parser.PatternInExpr), tableInfo)
				selectivity *= inSel
			case explain.OpConditionCodeLike:
				likeSel := estimateLikeSelectivity(cond.Value.(*parser.PatternLikeOrIlikeExpr), tableInfo)
				selectivity *= likeSel
			default:
				otherSel := estimateExprTreeSelectivity(cond.Expr, tableInfo)
				selectivity *= otherSel
			}
		}
	}

	// 其他条件（都未被索引覆盖）
	for _, otherExpr := range conjunct.OtherConditions.Data() {
		otherSel := estimateExprTreeSelectivity(otherExpr, tableInfo)
		selectivity *= otherSel
	}

	return selectivity
}
