package cost

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// evaluateBestIndexAccessCostLegacy 原有的递归方法（不合理的算法）
func evaluateBestIndexAccessCostTree(ctx *CostContext, indexes []*db.VirtualIndex,
	whereExpr parser.ExprNode, tableInfo *db.TableInfo) *QueryCost {
	if whereExpr == nil || len(indexes) == 0 {
		return nil
	}

	// 自底向上遍历表达式树，同时考虑所有虚拟索引
	result := estimateExprCost(ctx, whereExpr, indexes, tableInfo)

	if result != nil && result.Cost != nil && result.CanUseIndex {
		return result.Cost
	}

	return nil
}

// estimateExprCost 自底向上递归估算 WHERE 表达式的访问代价
//
//	estimateExprCost (入口，递归分发)
//	    ├── OR  → estimateOrExprCost  → Index Merge Union/Sort Union
//	    ├── AND → estimateAndExprCost → Index Merge Intersection 或选择最优单索引
//	    └── 叶子 → estimateSingleConditionExprCost             → 单条件索引匹配
//
// 核心逻辑：
//   - OR：选择性 = P(A) + P(B) - P(A)*P(B)，可使用 Index Merge Union
//   - AND：选择性 = P(A) * P(B)，需用合并后的选择性重新计算代价（recalculateIndexCostCustom）
//   - 叶子：匹配最优索引，计算单索引代价
func estimateExprCost(ctx *CostContext, expr parser.ExprNode, indexes []*db.VirtualIndex, tableInfo *db.TableInfo) *ExprCostResult {
	if expr == nil {
		return &ExprCostResult{CanUseIndex: false, Selectivity: 1.0}
	}

	if paren, ok := expr.(*parser.ParenthesesExpr); ok {
		return estimateExprCost(ctx, paren.Expr, indexes, tableInfo)
	}

	if binOp, ok := expr.(*parser.BinaryOperationExpr); ok {
		if binOp.Op == parser.OpLogicOr {
			return estimateOrExprCost(ctx, binOp, indexes, tableInfo)
		}
		if binOp.Op == parser.OpLogicAnd {
			return estimateAndExprCost(ctx, binOp, indexes, tableInfo)
		}
		return estimateSingleConditionExprCost(ctx, binOp, indexes, tableInfo)
	}

	// 非二元表达式的叶子节点.
	// in, between, like, etc.
	return estimateSingleConditionExprCost(ctx, expr, indexes, tableInfo)
}

// estimateOrExprCost handles OR expressions - may use Index Merge Union
func estimateOrExprCost(ctx *CostContext, binOp *parser.BinaryOperationExpr, indexes []*db.VirtualIndex,
	tableInfo *db.TableInfo) *ExprCostResult {

	leftResult := estimateExprCost(ctx, binOp.L, indexes, tableInfo)
	rightResult := estimateExprCost(ctx, binOp.R, indexes, tableInfo)

	combinedSelectivity := leftResult.Selectivity + rightResult.Selectivity -
		leftResult.Selectivity*rightResult.Selectivity
	if combinedSelectivity > 1.0 {
		combinedSelectivity = 1.0
	}

	estimatedRows := int64(float64(tableInfo.GetTableRows()) * combinedSelectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	if leftResult.CanUseIndex && rightResult.CanUseIndex {
		var allCandidates []*IndexCandidate
		allCandidates = append(allCandidates, leftResult.Indexes...)
		allCandidates = append(allCandidates, rightResult.Indexes...)

		if len(allCandidates) >= 1 {
			if len(allCandidates) >= 2 && hasDifferentIndexes(allCandidates) {
				mergeType := determineIndexMergeType(allCandidates)
				mergeCost := estimateIndexMergeUnionCost(ctx, allCandidates, tableInfo,
					combinedSelectivity, estimatedRows)

				if mergeType == "sort_union" && mergeCost != nil {
					sortBufferSize := getSortBufferSize(ctx.DB)
					sortBufferRows := calcSortBufferRows(sortBufferSize, int64(tableInfo.GetRowsPerPage())) // 这里的stats并不是union的数据
					sortCost := estimateSortCost80(ctx, estimatedRows, sortBufferRows)
					mergeCost.TotalCost += sortCost
					mergeCost.CPUCost += sortCost
				}

				if mergeCost != nil {
					return &ExprCostResult{
						AccessMethod: AccessMethodIndexRangeScan,
						Indexes:      allCandidates,
						Cost:         mergeCost,
						Selectivity:  combinedSelectivity,
						CanUseIndex:  true,
						IsIndexMerge: true,
						MergeType:    mergeType,
					}
				}
			} else if len(allCandidates) >= 1 {
				idx := allCandidates[0].Index
				if idx != nil {
					isEquality := allCandidates[0].IsEquality
					cost := estimateSingleIndexCost80(ctx, idx, tableInfo, allCandidates[0].Selectivity, estimatedRows, isEquality)
					return &ExprCostResult{
						AccessMethod: cost.AccessMethod,
						Indexes:      allCandidates,
						Cost:         cost,
						Selectivity:  combinedSelectivity,
						CanUseIndex:  true,
						IsIndexMerge: false,
						IsEquality:   isEquality,
					}
				}
			}
		}
	}

	tableScanCost := estimateTableScanCost80(ctx, tableInfo, combinedSelectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  combinedSelectivity,
		CanUseIndex:  false,
	}
}

// estimateAndExprCost handles AND expressions
func estimateAndExprCost(ctx *CostContext, binOp *parser.BinaryOperationExpr, indexes []*db.VirtualIndex,
	tableInfo *db.TableInfo) *ExprCostResult {

	tableRows := tableInfo.GetTableRows()
	if tableRows == 0 {
		return &ExprCostResult{CanUseIndex: false, Selectivity: 1.0}
	}

	leftResult := estimateExprCost(ctx, binOp.L, indexes, tableInfo)
	rightResult := estimateExprCost(ctx, binOp.R, indexes, tableInfo)

	// 计算合并后的选择性和行数
	combinedSelectivity := leftResult.Selectivity * rightResult.Selectivity
	if combinedSelectivity < 1.0/float64(tableRows) {
		combinedSelectivity = 1.0 / float64(tableRows)
	}

	estimatedRows := int64(float64(tableRows) * combinedSelectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	if leftResult.CanUseIndex && rightResult.CanUseIndex {
		if canUseIndexMergeIntersection(leftResult, rightResult) {
			intersectCost := estimateIndexMergeIntersectionCost(ctx,
				leftResult, rightResult, tableInfo, combinedSelectivity, estimatedRows)
			if intersectCost != nil {
				// 用新的选择性和行数重新计算代价
				// left和right是基于各自独立的选择性计算的。但当条件用 AND 连接后，
				// 实际返回的数据更少了，如果选择左边或右边索引，虽然仍要扫描那么多数据，
				// 最终返回的结果少了，而回表代价、排序代价等都应该基于最终的结果来计算的。
				leftCost := recalculateIndexCost(ctx, leftResult, tableInfo, combinedSelectivity, estimatedRows)
				rightCost := recalculateIndexCost(ctx, rightResult, tableInfo, combinedSelectivity, estimatedRows)

				bestCost := intersectCost
				bestResult := &ExprCostResult{
					AccessMethod: AccessMethodIndexRangeScan,
					Indexes:      append(leftResult.Indexes, rightResult.Indexes...),
					Cost:         intersectCost,
					Selectivity:  combinedSelectivity,
					CanUseIndex:  true,
					IsIndexMerge: true,
					MergeType:    "intersect",
				}

				if leftCost != nil && leftCost.TotalCost < bestCost.TotalCost {
					bestCost = leftCost
					bestResult = &ExprCostResult{
						AccessMethod: leftCost.AccessMethod,
						Indexes:      leftResult.Indexes,
						Cost:         leftCost,
						Selectivity:  combinedSelectivity,
						CanUseIndex:  true,
						IsIndexMerge: leftResult.IsIndexMerge,
						MergeType:    leftResult.MergeType,
					}
				}
				if rightCost != nil && rightCost.TotalCost < bestCost.TotalCost {
					bestResult = &ExprCostResult{
						AccessMethod: rightCost.AccessMethod,
						Indexes:      rightResult.Indexes,
						Cost:         rightCost,
						Selectivity:  combinedSelectivity,
						CanUseIndex:  true,
						IsIndexMerge: rightResult.IsIndexMerge,
						MergeType:    rightResult.MergeType,
					}
				}
				return bestResult
			}
		}

		var bestResult *ExprCostResult
		if leftResult.Selectivity <= rightResult.Selectivity {
			bestResult = leftResult
		} else {
			bestResult = rightResult
		}

		newCost := recalculateIndexCost(ctx, bestResult, tableInfo, combinedSelectivity, estimatedRows)
		if newCost != nil {
			return &ExprCostResult{
				AccessMethod: newCost.AccessMethod,
				Indexes:      bestResult.Indexes,
				Cost:         newCost,
				Selectivity:  combinedSelectivity,
				CanUseIndex:  true,
				IsIndexMerge: bestResult.IsIndexMerge,
				MergeType:    bestResult.MergeType,
			}
		}
	} else if leftResult.CanUseIndex {
		newCost := recalculateIndexCost(ctx, leftResult, tableInfo, combinedSelectivity, estimatedRows)
		if newCost != nil {
			return &ExprCostResult{
				AccessMethod: newCost.AccessMethod,
				Indexes:      leftResult.Indexes,
				Cost:         newCost,
				Selectivity:  combinedSelectivity,
				CanUseIndex:  true,
				IsIndexMerge: leftResult.IsIndexMerge,
				MergeType:    leftResult.MergeType,
			}
		}
	} else if rightResult.CanUseIndex {
		newCost := recalculateIndexCost(ctx, rightResult, tableInfo, combinedSelectivity, estimatedRows)
		if newCost != nil {
			return &ExprCostResult{
				AccessMethod: newCost.AccessMethod,
				Indexes:      rightResult.Indexes,
				Cost:         newCost,
				Selectivity:  combinedSelectivity,
				CanUseIndex:  true,
				IsIndexMerge: rightResult.IsIndexMerge,
				MergeType:    rightResult.MergeType,
			}
		}
	}

	tableScanCost := estimateTableScanCost80(ctx, tableInfo, combinedSelectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  combinedSelectivity,
		CanUseIndex:  false,
	}
}

// estimateSingleConditionExprCost handles non-binary expressions
func estimateSingleConditionExprCost(ctx *CostContext, expr parser.ExprNode, indexes []*db.VirtualIndex,
	tableInfo *db.TableInfo) *ExprCostResult {

	candidate := findBestIndexCandidateForSingleCondition(expr, indexes, tableInfo)
	if candidate != nil {
		selectivity := candidate.Selectivity
		estimatedRows := int64(float64(tableInfo.GetTableRows()) * selectivity)
		if estimatedRows < 1 {
			estimatedRows = 1
		}

		cost := estimateSingleIndexCost80(ctx, candidate.Index, tableInfo, selectivity, estimatedRows, candidate.IsEquality)
		return &ExprCostResult{
			AccessMethod: cost.AccessMethod,
			Indexes:      []*IndexCandidate{candidate},
			Cost:         cost,
			Selectivity:  selectivity,
			CanUseIndex:  true,
			IsEquality:   candidate.IsEquality,
		}
	}

	selectivity := estimateExprTreeSelectivity(expr, tableInfo)
	estimatedRows := int64(float64(tableInfo.GetTableRows()) * selectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	tableScanCost := estimateTableScanCost80(ctx, tableInfo, selectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  selectivity,
		CanUseIndex:  false,
	}
}

// isEqualityForCost checks if condition should use equality cost model
// This is different from isEqualityCondition used for Index Merge decisions:
// - For Index Merge: IN is considered equality (results sorted by PK)
// - For Cost estimation: IN uses range cost model (MySQL shows as "range" access)
func isEqualityForCost(expr parser.ExprNode) bool {
	if expr == nil {
		return false
	}
	switch e := expr.(type) {
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpEQ {
			return true
		}
		if e.Op == parser.OpLogicAnd {
			return isEqualityForCost(e.L) && isEqualityForCost(e.R)
		}
		return false
	case *parser.ParenthesesExpr:
		return isEqualityForCost(e.Expr)
	// IN is NOT equality for cost purposes - MySQL uses "range" access type
	default:
		return false
	}
}

// findBestIndexCandidateForSingleCondition finds the best index candidate for a single condition
// 复合索引处理：
// 1. 检查复合索引能使用多少前缀列
// 2. 使用正确的前缀基数来估算选择性
// 3. 考虑等值前缀之后的范围条件
func findBestIndexCandidateForSingleCondition(expr parser.ExprNode, indexes []*db.VirtualIndex,
	tableInfo *db.TableInfo) *IndexCandidate {

	// Extract columns with their base table names for multi-layer subquery support
	exprCols := extractAllColumnsWithTable(expr)
	if len(exprCols) == 0 {
		return nil
	}

	// Determine if this is an equality condition for cost purposes
	// Note: IN is treated as range for cost, not equality
	isEquality := isEqualityForCost(expr)

	var bestCandidate *IndexCandidate

	for _, idx := range indexes {
		if idx == nil || len(idx.ColumnsL) == 0 {
			continue
		}

		// Match composite index - determine how many prefix columns can be used
		match := matchCompositeIndex(expr, idx, tableInfo)
		if match == nil || match.MatchedPrefixLen == 0 {
			// No prefix match, check if leading column can be used for range/IN/LIKE
			leadingCol := idx.ColumnsL[0]
			indexTable := idx.TableL

			// Check if any column in expression matches the index's leading column
			colInfo, colExists := exprCols[leadingCol]
			if !colExists {
				continue
			}

			// Verify table matches for multi-table queries
			if !colInfo.matchTable(indexTable) {
				continue
			}

			// Calculate selectivity for single-column usage (range, IN, LIKE)
			idxSelectivity := calculateIndexSelectivity(expr, idx, tableInfo)

			if (idx.Exist && idxSelectivity > 0.5) || (!idx.Exist && idxSelectivity > 0.8) {
				continue
			}

			if bestCandidate == nil || idxSelectivity < bestCandidate.Selectivity {
				bestCandidate = &IndexCandidate{
					Index:       idx,
					Selectivity: idxSelectivity,
					Condition:   expr,
					IsEquality:  isEquality,
				}
			}
			continue
		}

		// Composite index matched - calculate selectivity using prefix cardinality
		idxSelectivity := calculateCompositeIndexSelectivity(match, expr, tableInfo)

		if (idx.Exist && idxSelectivity > 0.5) || (!idx.Exist && idxSelectivity > 0.8) {
			continue
		}

		// For composite index, isEquality is true if all matched columns are equality conditions
		// and there's no range condition on the next column
		compositeIsEquality := match.MatchedPrefixLen > 0 && !match.HashRange()

		if bestCandidate == nil || idxSelectivity < bestCandidate.Selectivity {
			bestCandidate = &IndexCandidate{
				Index:       idx,
				Selectivity: idxSelectivity,
				Condition:   expr,
				IsEquality:  compositeIsEquality,
			}
		}
	}

	return bestCandidate
}
