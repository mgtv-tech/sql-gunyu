package cost

import (
	"fmt"
	"math"

	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/opcode"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
)

// CostEstimateOptions 成本估算选项
type CostEstimateOptions struct {
	// IncludeSubqueryCost 是否计算子查询的成本
	// 默认为false，不计算子查询成本
	IncludeSubqueryCost bool
}

// DefaultCostEstimateOptions 返回默认的成本估算选项
func DefaultCostEstimateOptions() *CostEstimateOptions {
	return &CostEstimateOptions{
		IncludeSubqueryCost: false,
	}
}

// EstimateCost80ForNewIndex ： 函数用来估算如果创建和使用新索引后的查询成本
func EstimateCost80ForNewIndex(indexes []*db.VirtualIndex, table *explain.SQLAbstractTable, tableStats map[string]*db.TableStats) *QueryCost {
	return EstimateCost80ForNewIndexWithOptions(indexes, table, tableStats, nil)
}

// EstimateCost80ForNewIndexWithOptions 带选项的成本估算函数
// 参数说明：
//   - indexes: 准备创建的不存在的新索引
//   - table: 查询的抽象语法树
//   - tableStats: 表的统计信息
//   - opts: 成本估算选项，如果为nil则使用默认选项
func EstimateCost80ForNewIndexWithOptions(indexes []*db.VirtualIndex, table *explain.SQLAbstractTable,
	tableStats map[string]*db.TableStats, opts *CostEstimateOptions) *QueryCost {
	if opts == nil {
		opts = DefaultCostEstimateOptions()
	}
	cost := &QueryCost{
		JoinCosts: make([]JoinCost, 0),
	}

	if table == nil || len(tableStats) == 0 || len(indexes) == 0 {
		return cost
	}

	// 1. 获取表统计信息
	tableName := table.GetTableName()
	if tableName == nil {
		return cost
	}

	// 从统计信息Map中查找对应表的统计信息
	stats := tableStats[tableName.Name.L]
	if stats == nil {
		stats = tableStats[tableName.Name.O]
		if stats == nil {
			return cost
		}
	}

	// 2. 评估WHERE条件的索引使用
	whereExpr := table.GetWhereExpr()

	// 评估所有虚拟索引，找到最佳访问方法。考虑Index Merge（Union和Intersection）
	bestCost := evaluateBestIndexAccessCost(indexes, whereExpr, stats)

	if bestCost != nil {
		cost = bestCost
	} else {
		// 没有索引可用，估算全表扫描成本
		selectivity := 1.0
		if whereExpr != nil {
			selectivity = EstimateExprTreeSelectivity80(whereExpr, stats)
		}
		estimatedRows := int64(float64(stats.TotalRows) * selectivity)
		if estimatedRows < 1 {
			estimatedRows = 1
		}
		cost = estimateTableScanCost80(stats, selectivity, estimatedRows)
	}

	// 3. 评估JOIN优化
	// 检查是否有虚拟索引能加速ON/USING列的连接
	joinCost := evaluateJoinIndexBenefit(indexes, table, stats)
	if joinCost != nil {
		cost.JoinCosts = append(cost.JoinCosts, *joinCost)
	}

	// 4. 评估ORDER BY优化
	// 检查是否有虚拟索引能避免filesort
	if table.GetOrds() != nil {
		sortOptimized := canIndexOptimizeOrderBy(indexes, table.GetOrds(), stats)
		if sortOptimized {
			cost.NeedsSorting = false
			cost.SortCost = 0
			cost.Details += " (ORDER BY optimized by index)"
		} else {
			cost.NeedsSorting = true
			cost.SortCost = estimateSortCost80(cost.EstimatedRows)
		}
	}

	// 5. 评估GROUP BY优化
	// 检查是否有虚拟索引能避免临时表
	if table.GetGroup() != nil {
		groupOptimized := canIndexOptimizeGroupBy(indexes, table.GetGroup(), stats)
		if groupOptimized {
			cost.NeedsGrouping = false
			cost.GroupCost = 0
			cost.Details += " (GROUP BY optimized by index)"
		} else {
			cost.NeedsGrouping = true
			cost.GroupCost = estimateGroupCost80(cost.EstimatedRows)
		}
	}

	// 6. 评估子查询成本（可选）
	cost.SubqueryCosts = make([]SubqueryCost, 0)
	cost.TotalSubqueryCost = 0

	// 只有当选项启用时才计算子查询成本
	if opts.IncludeSubqueryCost {
		// 6.1 评估WHERE子查询成本
		for _, whereSub := range table.GetWhereSubs() {
			subCost := estimateSubqueryCost80(indexes, whereSub, tableStats, cost.EstimatedRows, opts)
			if subCost != nil {
				cost.SubqueryCosts = append(cost.SubqueryCosts, *subCost)
				cost.TotalSubqueryCost += subCost.TotalCost
			}
		}

		// 6.2 评估SELECT字段中的子查询成本
		for _, fieldSub := range table.GetFieldsSubs() {
			subCost := estimateSubqueryCost80(indexes, fieldSub, tableStats, cost.EstimatedRows, opts)
			if subCost != nil {
				// SELECT字段中的标量子查询对每行执行一次
				subCost.SubqueryType = SubqueryTypeScalar
				cost.SubqueryCosts = append(cost.SubqueryCosts, *subCost)
				cost.TotalSubqueryCost += subCost.TotalCost
			}
		}

		// 6.3 评估subTables成本（JOIN或UNION子节点）
		for _, subTable := range table.GetSubTables() {
			subCost := estimateSubTableCost80(indexes, subTable, tableStats, cost.EstimatedRows, opts)
			if subCost != nil {
				cost.SubqueryCosts = append(cost.SubqueryCosts, *subCost)
				cost.TotalSubqueryCost += subCost.TotalCost
			}
		}
	}

	// 7. 汇总最终成本
	cost.TotalCost += cost.SortCost + cost.GroupCost + cost.TotalSubqueryCost
	cost.QueryCost = cost.TotalCost

	return cost
}

// evaluateBestIndexAccessCost 评估所有虚拟索引并返回最佳访问成本
//
// 核心思想：自底向上遍历WHERE表达式树，在每个节点考虑所有可用的虚拟索引
// 这允许OR条件的不同分支使用不同的索引来实现Index Merge
//
// 示例: WHERE (a=1 OR b=2) AND c=3
//
//	       AND
//	      /   \
//	    OR    c=3
//	   /  \
//	a=1   b=2
//
// 分析顺序（自底向上）：
//  1. 叶子节点: a=1 → idx_a, b=2 → idx_b, c=3 → idx_c
//  2. OR节点: 左右使用不同索引 → 考虑 Index Merge Union
//  3. AND节点: 从左右子树中选择最佳方案，或考虑 Index Merge Intersection
func evaluateBestIndexAccessCost(indexes []*db.VirtualIndex, whereExpr ast.ExprNode, stats *db.TableStats) *QueryCost {
	if whereExpr == nil || len(indexes) == 0 {
		return nil
	}

	// 自底向上遍历表达式树，同时考虑所有虚拟索引
	result := estimateExprCostWithMultipleIndexes(whereExpr, indexes, stats)

	if result != nil && result.Cost != nil && result.CanUseIndex {
		return result.Cost
	}

	return nil
}

// estimateExprCostWithMultipleIndexes 自底向上估算表达式成本，考虑所有虚拟索引
//
// 这是核心函数，实现了跨不同虚拟索引的Index Merge
//
// 返回值 ExprCostResult 包含：
//   - CanUseIndex: 该子树是否可以使用索引
//   - Indexes: 使用的索引候选列表（可能多个，用于Index Merge）
//   - Selectivity: 该子树的选择率
//   - IsIndexMerge: 是否是Index Merge
//   - MergeType: "union" / "sort_union" / "intersect"
//
// 处理流程：
//  1. 遇到叶子条件（如 a=1）→ 从所有虚拟索引中找最佳的
//  2. 遇到OR节点 → 递归处理左右子树，考虑Index Merge Union
//  3. 遇到AND节点 → 递归处理左右子树，选择最佳索引或Index Merge Intersection
func estimateExprCostWithMultipleIndexes(expr ast.ExprNode, indexes []*db.VirtualIndex, stats *db.TableStats) *ExprCostResult {
	if expr == nil {
		return &ExprCostResult{CanUseIndex: false, Selectivity: 1.0}
	}

	// 处理括号表达式：直接递归处理内部表达式
	if paren, ok := expr.(*ast.ParenthesesExpr); ok {
		return estimateExprCostWithMultipleIndexes(paren.Expr, indexes, stats)
	}

	// 处理二元操作（AND, OR, 比较运算符）
	if binOp, ok := expr.(*ast.BinaryOperationExpr); ok {
		return estimateBinaryExprCostWithMultipleIndexes(binOp, indexes, stats)
	}

	// 处理其他表达式类型（IN, BETWEEN, IS NULL 等叶子条件）
	return estimateLeafExprCostWithMultipleIndexes(expr, indexes, stats)
}

// estimateBinaryExprCostWithMultipleIndexes 处理二元操作表达式
//
// 根据操作符类型分发到不同的处理函数：
//   - OR  → estimateOrExprCostWithMultipleIndexes  (可能产生Index Merge Union)
//   - AND → estimateAndExprCostWithMultipleIndexes (可能产生Index Merge Intersection)
//   - 比较运算符 → estimateComparisonExprCostWithMultipleIndexes
func estimateBinaryExprCostWithMultipleIndexes(binOp *ast.BinaryOperationExpr, indexes []*db.VirtualIndex,
	stats *db.TableStats) *ExprCostResult {

	// 处理OR - 可能使用不同索引做 Index Merge Union
	if binOp.Op == opcode.LogicOr {
		return estimateOrExprCostWithMultipleIndexes(binOp, indexes, stats)
	}

	// 处理AND - 选择最佳索引，或考虑 Index Merge Intersection
	if binOp.Op == opcode.LogicAnd {
		return estimateAndExprCostWithMultipleIndexes(binOp, indexes, stats)
	}

	// 处理比较运算符（=, <, >, <=, >=, <>）- 从所有索引中找最佳的
	return estimateComparisonExprCostWithMultipleIndexes(binOp, indexes, stats)
}

// estimateOrExprCostWithMultipleIndexes 处理OR表达式 - 可能使用不同索引做Index Merge Union
//
// 这是实现跨不同虚拟索引Index Merge的关键函数
// 例如: WHERE a = 1 OR b = 2 可以用 idx_a 处理左分支，idx_b 处理右分支
//
// MySQL Index Merge Union 的两种类型：
//
//  1. "union" (ROR - Rowid Ordered Retrieval)
//     - 条件：每个分支都是等值条件（或等值条件的AND）
//     - 特点：每个索引扫描返回的rowid已经有序，可以直接归并
//     - EXPLAIN显示: Using union(idx_a, idx_b)
//
//  2. "sort_union"
//     - 条件：分支包含范围条件（如 a < 10）
//     - 特点：需要先收集所有rowid，排序后再归并
//     - EXPLAIN显示: Using sort_union(idx_a, idx_b)
//     - 额外成本：排序成本
//
// 处理流程：
//
//	       OR
//	      /  \
//	   左子树  右子树
//	     ↓      ↓
//	 递归分析  递归分析
//	     ↓      ↓
//	leftResult rightResult
//	          ↓
//	 判断是否可以Index Merge:
//	 - 两边都能用索引？
//	 - 使用相同索引 → 单索引范围扫描
//	 - 使用不同索引 → Index Merge Union
func estimateOrExprCostWithMultipleIndexes(binOp *ast.BinaryOperationExpr, indexes []*db.VirtualIndex,
	stats *db.TableStats) *ExprCostResult {

	// 步骤1: 递归估算左右子树（自底向上）
	leftResult := estimateExprCostWithMultipleIndexes(binOp.L, indexes, stats)
	rightResult := estimateExprCostWithMultipleIndexes(binOp.R, indexes, stats)

	// 计算OR条件的组合选择率
	// 概率公式: P(A OR B) = P(A) + P(B) - P(A AND B)
	// 假设独立性: P(A AND B) = P(A) * P(B)
	// 因此: P(A OR B) = P(A) + P(B) - P(A)*P(B)
	combinedSelectivity := leftResult.Selectivity + rightResult.Selectivity -
		leftResult.Selectivity*rightResult.Selectivity
	if combinedSelectivity > 1.0 {
		combinedSelectivity = 1.0
	}

	estimatedRows := int64(float64(stats.TotalRows) * combinedSelectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	// 步骤2: 如果左右分支都能用索引（可能是不同的索引），尝试Index Merge Union
	if leftResult.CanUseIndex && rightResult.CanUseIndex {
		// 收集左右分支的所有索引候选
		var allCandidates []*IndexCandidate
		allCandidates = append(allCandidates, leftResult.Indexes...)
		allCandidates = append(allCandidates, rightResult.Indexes...)

		// 有候选索引时，尝试Index Merge
		if len(allCandidates) >= 1 {
			// 检查是否使用了不同的索引（真正的Index Merge）还是同一索引
			if len(allCandidates) >= 2 && hasDifferentIndexes(allCandidates) {
				// 情况1: 不同索引 → 使用Index Merge Union
				// 根据条件类型决定使用 "union"（ROR）还是 "sort_union"
				mergeType := determineIndexMergeType(allCandidates)
				mergeCost := estimateIndexMergeUnionCost80(allCandidates, stats,
					combinedSelectivity, estimatedRows)

				// sort_union需要额外的排序成本（因为范围条件返回的rowid无序）
				if mergeType == "sort_union" && mergeCost != nil {
					sortCost := estimateSortCost80(estimatedRows)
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
				// 情况2: 同一索引可以处理两个分支（如 a = 1 OR a = 2）
				// 这种情况不需要Index Merge，使用单索引范围扫描即可
				idx := allCandidates[0].Index
				cost := estimateSingleIndexCost80(idx, stats, combinedSelectivity, estimatedRows)
				return &ExprCostResult{
					AccessMethod: cost.AccessMethod,
					Indexes:      allCandidates,
					Cost:         cost,
					Selectivity:  combinedSelectivity,
					CanUseIndex:  true,
					IsIndexMerge: false,
				}
			}
		}
	}

	// 步骤3: 如果Index Merge不可行或成本不划算，回退到全表扫描
	// OR条件下，如果有一边无法使用索引，整个条件可能需要全表扫描
	tableScanCost := estimateTableScanCost80(stats, combinedSelectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  combinedSelectivity,
		CanUseIndex:  false,
	}
}

// determineIndexMergeType 判断应该使用哪种Index Merge类型
//
// MySQL中有两种Index Merge Union的实现方式：
//
//  1. "union" (ROR - Rowid Ordered Retrieval 行ID有序检索)
//     - 适用条件：所有分支都是等值条件（如 a=1, b=2）
//     - 原理：等值条件的索引扫描返回的rowid天然有序，可以直接归并
//     - 优点：无需额外排序，效率更高
//     - EXPLAIN显示：Using union(idx_a, idx_b); Using where
//
//  2. "sort_union"
//     - 适用条件：分支中包含范围条件（如 a < 10, b BETWEEN 1 AND 5）
//     - 原理：范围条件返回的rowid可能无序，需要先收集所有rowid，排序后再归并去重
//     - 缺点：需要额外的排序开销
//     - EXPLAIN显示：Using sort_union(idx_a, idx_b); Using where
func determineIndexMergeType(candidates []*IndexCandidate) string {
	for _, c := range candidates {
		if !isEqualityCondition(c.Condition) {
			return "sort_union"
		}
	}
	return "union"
}

// isEqualityCondition 检查条件是否为等值条件（或等值条件的AND组合）
//
// 等值条件的重要性：
// - 等值条件在B+树索引中总是返回rowid有序的结果（ROR属性）
// - 这是因为B+树的叶子节点本身就是按key排序的，等值查找定位到唯一位置
// - 而范围条件可能跨越多个叶子页，返回的rowid不保证全局有序
//
// 示例：
//   - a = 1          → true (单个等值条件)
//   - a = 1 AND b = 2 → true (多个等值条件的AND)
//   - a IN (1, 2, 3)  → true (IN被视为多个等值的OR，但MySQL优化器特殊处理)
//   - a < 10         → false (范围条件)
//   - a = 1 OR b = 2 → false (OR需要特殊处理，不是简单的ROR)
func isEqualityCondition(expr ast.ExprNode) bool {
	if expr == nil {
		return false
	}

	switch e := expr.(type) {
	case *ast.BinaryOperationExpr:
		// Equality operators
		if e.Op == opcode.EQ {
			return true
		}
		// AND of equalities is also ROR
		if e.Op == opcode.LogicAnd {
			return isEqualityCondition(e.L) && isEqualityCondition(e.R)
		}
		// Range operators require sort_union
		return false

	case *ast.ParenthesesExpr:
		return isEqualityCondition(e.Expr)

	case *ast.PatternInExpr:
		// IN with list of values is like multiple equalities - ROR
		return !e.Not

	default:
		return false
	}
}

// hasDifferentIndexes 检查候选索引列表中是否包含不同的索引
//
// 这个检查用于确定是否可以进行真正的Index Merge：
// - 如果所有候选都来自同一个索引，那只需要单索引范围扫描
// - 如果候选来自不同索引，才需要进行Index Merge操作
//
// 示例：
//   - [idx_a(a=1), idx_a(a=2)]     → false (同一索引，使用单索引范围扫描)
//   - [idx_a(a=1), idx_b(b=2)]     → true  (不同索引，可以Index Merge)
func hasDifferentIndexes(candidates []*IndexCandidate) bool {
	if len(candidates) < 2 {
		return false
	}
	firstIdxName := candidates[0].Index.Name
	for i := 1; i < len(candidates); i++ {
		if candidates[i].Index.Name != firstIdxName {
			return true
		}
	}
	return false
}

// estimateAndExprCostWithMultipleIndexes handles AND expressions with multiple virtual indexes
//
// For AND conditions, MySQL can use:
// 1. Single best index - pick the index with best selectivity, other conditions act as filters
// 2. Index Merge Intersection - rare, requires both sides to be equality conditions on different indexes
//
// Example analysis for: (a=1 OR a=2) AND (b=1 AND (c=1 OR c=4))
//
//	         AND  ← we are here
//	        /   \
//	     OR       AND
//	    / \      /   \
//	a=1  a=2   b=1   OR
//	                /  \
//	             c=1   c=4
//
// Left subtree (a=1 OR a=2): uses idx_a, selectivity = sel_a_combined
// Right subtree (b=1 AND (c=1 OR c=4)): best of idx_b or idx_c, selectivity = sel_b * sel_c_combined
//
// We compare costs and pick the better approach:
// - Use idx_a with combined selectivity (left_sel * right_sel)
// - Use best index from right with combined selectivity
// - Consider Index Merge Intersection if both are equality conditions on different indexes
func estimateAndExprCostWithMultipleIndexes(binOp *ast.BinaryOperationExpr, indexes []*db.VirtualIndex,
	stats *db.TableStats) *ExprCostResult {

	// 步骤1: 递归估算左右子树（自底向上）
	leftResult := estimateExprCostWithMultipleIndexes(binOp.L, indexes, stats)
	rightResult := estimateExprCostWithMultipleIndexes(binOp.R, indexes, stats)

	// 计算AND条件的组合选择率
	// 概率公式（假设独立性）: P(A AND B) = P(A) * P(B)
	// 注意：实际情况下列之间可能存在相关性，这里简化处理
	combinedSelectivity := leftResult.Selectivity * rightResult.Selectivity
	if combinedSelectivity < 1.0/float64(stats.TotalRows) {
		combinedSelectivity = 1.0 / float64(stats.TotalRows)
	}

	estimatedRows := int64(float64(stats.TotalRows) * combinedSelectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	// 步骤2: 根据左右子树的索引使用情况选择最佳策略

	// 情况1: 两边都能使用索引
	if leftResult.CanUseIndex && rightResult.CanUseIndex {
		// 检查是否可以使用Index Merge Intersection
		// 要求：两边必须使用不同索引，且都是等值条件（ROR）
		if canUseIndexMergeIntersection(leftResult, rightResult) {
			intersectCost := estimateIndexMergeIntersectionCost(
				leftResult, rightResult, stats, combinedSelectivity, estimatedRows)
			if intersectCost != nil {
				// Compare with single-index costs
				leftCost := recalculateIndexCost(leftResult, stats, combinedSelectivity, estimatedRows)
				rightCost := recalculateIndexCost(rightResult, stats, combinedSelectivity, estimatedRows)

				// Choose the best option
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

		// 不能使用Intersection，选择选择率更好（更小）的那边的索引
		// 另一边的条件作为过滤条件（filter）应用于索引扫描的结果
		var bestResult *ExprCostResult
		if leftResult.Selectivity <= rightResult.Selectivity {
			bestResult = leftResult
		} else {
			bestResult = rightResult
		}

		newCost := recalculateIndexCost(bestResult, stats, combinedSelectivity, estimatedRows)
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
		// 情况2: 只有左边能使用索引
		// 右边条件作为过滤条件应用于左边索引扫描的结果
		newCost := recalculateIndexCost(leftResult, stats, combinedSelectivity, estimatedRows)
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
		// 情况3: 只有右边能使用索引
		// 左边条件作为过滤条件应用于右边索引扫描的结果
		newCost := recalculateIndexCost(rightResult, stats, combinedSelectivity, estimatedRows)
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

	// 情况4: 两边都不能使用索引，回退到全表扫描
	tableScanCost := estimateTableScanCost80(stats, combinedSelectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  combinedSelectivity,
		CanUseIndex:  false,
	}
}

// canUseIndexMergeIntersection 检查是否可以使用 Index Merge Intersection
//
// Index Merge Intersection 是AND条件下的优化策略：
// - 原理：分别用两个索引扫描，对返回的rowid集合求交集，只访问交集部分的数据行
// - 适用场景：WHERE a=1 AND b=2，且a和b分别有独立索引
//
// MySQL对Intersection的要求比Union更严格：
//  1. 必须使用不同的索引（同一索引直接用复合索引更高效）
//  2. 两边都必须是等值条件（ROR属性），保证rowid有序以便高效求交集
//  3. 条件必须覆盖索引的所有前缀列（这样才能保证ROR）
//
// 为什么Intersection比Union少见：
// - 大多数情况下，选择性更好的单索引 + 过滤比Intersection更高效
// - Intersection需要两次索引扫描 + 交集运算的开销
// - 只有当两个条件的选择性都很好，且交集很小时才有优势
//
// EXPLAIN显示：Using intersect(idx_a, idx_b); Using where
func canUseIndexMergeIntersection(left, right *ExprCostResult) bool {
	if left == nil || right == nil {
		return false
	}
	if !left.CanUseIndex || !right.CanUseIndex {
		return false
	}
	if len(left.Indexes) == 0 || len(right.Indexes) == 0 {
		return false
	}

	// Check if using different indexes
	leftIdxName := left.Indexes[0].Index.Name
	rightIdxName := right.Indexes[0].Index.Name
	if leftIdxName == rightIdxName {
		return false
	}

	// Both must be equality-based (not from sort_union which has range conditions)
	// If either side is an Index Merge, check its type
	if left.IsIndexMerge && left.MergeType == "sort_union" {
		return false
	}
	if right.IsIndexMerge && right.MergeType == "sort_union" {
		return false
	}

	// Check if conditions are equality-based
	for _, c := range left.Indexes {
		if !isEqualityCondition(c.Condition) {
			return false
		}
	}
	for _, c := range right.Indexes {
		if !isEqualityCondition(c.Condition) {
			return false
		}
	}

	return true
}

// estimateIndexMergeIntersectionCost 估算 Index Merge Intersection 的成本
//
// 成本构成：
//  1. 索引扫描成本：两个索引各自的B+树遍历和叶子页读取
//  2. 交集运算成本：归并两个有序的rowid列表（类似归并排序的merge阶段）
//  3. 数据访问成本：根据交集结果回表读取数据行
//
// 成本计算公式（MySQL 8.0）：
//
//	IO成本 = Σ(索引树高 × 块读取成本) + Σ(扫描行数 × 每行索引读取成本) + 数据页访问成本
//	CPU成本 = Σ(扫描行数 × 行评估成本) + 交集运算成本 + 最终结果行评估成本
//	总成本 = IO成本 + CPU成本 + Index Merge固定开销
func estimateIndexMergeIntersectionCost(left, right *ExprCostResult, stats *db.TableStats,
	combinedSelectivity float64, estimatedRows int64) *QueryCost {

	if left == nil || right == nil || stats == nil {
		return nil
	}

	cost := &QueryCost{
		AccessMethod:  AccessMethodIndexRangeScan,
		EstimatedRows: estimatedRows,
		JoinCosts:     make([]JoinCost, 0),
	}

	// 第一部分：计算两个索引的扫描成本
	var totalIOCost, totalCPUCost float64
	var indexNames []string

	// 扫描左边索引的成本
	for _, c := range left.Indexes {
		indexNames = append(indexNames, c.Index.Name)
		branchRows := int64(float64(stats.TotalRows) * c.Selectivity)
		if branchRows < 1 {
			branchRows = 1
		}
		// B+树遍历成本（树高 × 块读取成本）
		totalIOCost += float64(c.Index.Statistics.TreeHeight) * MemoryBlockReadCost80
		// 索引叶子页读取成本（每行约0.0077，基于MySQL 8.0成本常量）
		totalIOCost += float64(branchRows) * 0.0077
		// CPU评估成本
		totalCPUCost += float64(branchRows) * RowEvaluateCost80
	}

	// 扫描右边索引的成本（同理）
	for _, c := range right.Indexes {
		indexNames = append(indexNames, c.Index.Name)
		branchRows := int64(float64(stats.TotalRows) * c.Selectivity)
		if branchRows < 1 {
			branchRows = 1
		}
		totalIOCost += float64(c.Index.Statistics.TreeHeight) * MemoryBlockReadCost80
		totalIOCost += float64(branchRows) * 0.0077
		totalCPUCost += float64(branchRows) * RowEvaluateCost80
	}

	// 第二部分：交集运算成本
	// 归并两个有序的rowid列表，时间复杂度 O(leftRows + rightRows)
	leftRows := int64(float64(stats.TotalRows) * left.Selectivity)
	rightRows := int64(float64(stats.TotalRows) * right.Selectivity)
	intersectCost := float64(leftRows+rightRows) * KeyCompareCost80

	// 第三部分：回表读取数据行的成本
	// 只有交集中的行需要回表
	rowsPerPage := float64(100.0)
	if stats.RowsPerPage > 0 {
		rowsPerPage = float64(stats.RowsPerPage)
	}
	dataPages := int64(math.Ceil(float64(estimatedRows) / rowsPerPage))
	dataAccessCost := float64(dataPages) * MemoryBlockReadCost80

	// 汇总各项成本
	cost.IOCost = totalIOCost + dataAccessCost
	cost.CPUCost = totalCPUCost + intersectCost + float64(estimatedRows)*RowEvaluateCost80
	// 总成本 = IO成本 + CPU成本 + Index Merge固定开销
	cost.TotalCost = cost.IOCost + cost.CPUCost + IndexMergeCost80

	// 填充详细信息字段
	cost.IndexUsed = fmt.Sprintf("%v", indexNames)
	cost.Details = fmt.Sprintf("Index Merge Intersection (MySQL 8.0): %v, %d final rows",
		indexNames, estimatedRows)

	// 填充EXPLAIN兼容字段
	cost.QueryCost = cost.TotalCost
	cost.ReadCost = cost.IOCost
	cost.EvalCost = cost.CPUCost
	cost.Filtered = combinedSelectivity * 100.0     // 过滤百分比（0-100）
	cost.RowsExaminedPerScan = leftRows + rightRows // 扫描的总行数（两个索引之和）
	cost.RowsProducedPerJoin = estimatedRows        // 最终产出行数（交集大小）

	return cost
}

// recalculateIndexCost 使用新的选择率重新计算索引成本
//
// 为什么需要重新计算：
// 在处理AND表达式时，我们可能选择了左子树或右子树的索引，
// 但最终的选择率是两边的乘积（更小），所以需要用新的选择率重新估算成本。
//
// 示例：WHERE a=1 AND b=2
//   - 左子树(a=1)：使用idx_a，选择率=0.1
//   - 右子树(b=2)：使用idx_b，选择率=0.05
//   - 如果选择idx_a，实际选择率应该是 0.1 × 0.05 = 0.005（因为还要过滤b=2）
//   - 需要用0.005重新计算idx_a的成本
func recalculateIndexCost(result *ExprCostResult, stats *db.TableStats,
	newSelectivity float64, newEstimatedRows int64) *QueryCost {

	if result == nil || len(result.Indexes) == 0 {
		return nil
	}

	// If it's an Index Merge, recalculate merge cost
	if result.IsIndexMerge {
		return estimateIndexMergeUnionCost80(result.Indexes, stats, newSelectivity, newEstimatedRows)
	}

	// Single index cost
	return estimateSingleIndexCost80(result.Indexes[0].Index, stats, newSelectivity, newEstimatedRows)
}

// estimateComparisonExprCostWithMultipleIndexes 处理比较表达式（=, <, >, <=, >=, <>）
//
// 这是处理叶子条件的核心函数之一，负责：
//  1. 从所有可用的虚拟索引中找到能处理该条件的最佳索引
//  2. 计算使用该索引的成本
//  3. 如果没有合适的索引，回退到全表扫描
//
// 索引选择策略：
// - 检查条件涉及的列是否是某个索引的前导列（leftmost prefix）
// - 比较不同索引的选择率，选择选择率最低（最具选择性）的索引
// - 如果选择率超过40%，放弃使用索引（全表扫描可能更快）
func estimateComparisonExprCostWithMultipleIndexes(binOp *ast.BinaryOperationExpr, indexes []*db.VirtualIndex,
	stats *db.TableStats) *ExprCostResult {

	// Find the best index candidate from all virtual indexes
	candidate := findBestIndexCandidateFromAll(binOp, indexes, stats)

	if candidate != nil {
		selectivity := candidate.Selectivity
		estimatedRows := int64(float64(stats.TotalRows) * selectivity)
		if estimatedRows < 1 {
			estimatedRows = 1
		}

		cost := estimateSingleIndexCost80(candidate.Index, stats, selectivity, estimatedRows)
		return &ExprCostResult{
			AccessMethod: cost.AccessMethod,
			Indexes:      []*IndexCandidate{candidate},
			Cost:         cost,
			Selectivity:  selectivity,
			CanUseIndex:  true,
		}
	}

	// No index available - use selectivity estimation without index
	selectivity := EstimateExprTreeSelectivity80(binOp, stats)
	estimatedRows := int64(float64(stats.TotalRows) * selectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	tableScanCost := estimateTableScanCost80(stats, selectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  selectivity,
		CanUseIndex:  false,
	}
}

// estimateLeafExprCostWithMultipleIndexes 处理非二元表达式的叶子条件
//
// 支持的表达式类型：
//   - IN表达式：col IN (val1, val2, ...)
//   - BETWEEN表达式：col BETWEEN low AND high
//   - IS NULL / IS NOT NULL：col IS NULL
//   - LIKE表达式（前缀匹配）：col LIKE 'prefix%'
//   - 等等
//
// 处理逻辑与比较表达式类似：
//  1. 提取条件涉及的列
//  2. 从所有虚拟索引中找到最佳匹配
//  3. 计算索引扫描成本或回退到全表扫描
func estimateLeafExprCostWithMultipleIndexes(expr ast.ExprNode, indexes []*db.VirtualIndex,
	stats *db.TableStats) *ExprCostResult {

	// Find the best index candidate from all virtual indexes
	candidate := findBestIndexCandidateFromAll(expr, indexes, stats)

	if candidate != nil {
		selectivity := candidate.Selectivity
		estimatedRows := int64(float64(stats.TotalRows) * selectivity)
		if estimatedRows < 1 {
			estimatedRows = 1
		}

		cost := estimateSingleIndexCost80(candidate.Index, stats, selectivity, estimatedRows)
		return &ExprCostResult{
			AccessMethod: cost.AccessMethod,
			Indexes:      []*IndexCandidate{candidate},
			Cost:         cost,
			Selectivity:  selectivity,
			CanUseIndex:  true,
		}
	}

	// No index available
	selectivity := EstimateExprTreeSelectivity80(expr, stats)
	estimatedRows := int64(float64(stats.TotalRows) * selectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	tableScanCost := estimateTableScanCost80(stats, selectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  selectivity,
		CanUseIndex:  false,
	}
}

// findBestIndexCandidateFromAll 从所有可用的虚拟索引中找到最佳候选
//
// 选择标准：
//  1. 索引的前导列必须出现在表达式的列中（leftmost prefix rule）
//  2. 在满足条件1的索引中，选择选择率最低的索引
//  3. 如果选择率超过40%（即需要扫描超过40%的行），放弃使用索引
//
// 为什么使用40%阈值：
// - MySQL优化器通常认为，当需要访问超过20-30%的表行时，全表扫描可能更高效
// - 这是因为随机IO（索引回表）比顺序IO（全表扫描）代价更高
// - 我们使用40%作为保守估计，实际阈值取决于数据分布和硬件特性
//
// 返回值：最佳索引候选，包含索引信息、选择率和对应的条件表达式
func findBestIndexCandidateFromAll(expr ast.ExprNode, indexes []*db.VirtualIndex,
	stats *db.TableStats) *IndexCandidate {

	// Extract columns from expression
	exprCols := make(map[string]bool)
	extractAllColumns80(expr, exprCols)

	if len(exprCols) == 0 {
		return nil
	}

	var bestCandidate *IndexCandidate

	// Check all virtual indexes and find the best one
	for _, idx := range indexes {
		if idx == nil || len(idx.Columns) == 0 {
			continue
		}

		leadingCol := idx.Columns[0]
		if exprCols[leadingCol] {
			idxSelectivity := calculateIndexSelectivity(expr, idx, stats)

			// Don't use index if selectivity is too high (more than 40% of rows)
			if idxSelectivity > 0.4 {
				continue
			}

			// Use this index if it's better than current best
			if bestCandidate == nil || idxSelectivity < bestCandidate.Selectivity {
				bestCandidate = &IndexCandidate{
					Index:       idx,
					IsVirtual:   true,
					Selectivity: idxSelectivity,
					Condition:   expr,
				}
			}
		}
	}

	return bestCandidate
}

// evaluateJoinIndexBenefit 评估虚拟索引是否能优化JOIN性能
//
// JOIN优化原理：
// - 在Nested Loop Join中，驱动表的每一行都需要在被驱动表中查找匹配行
// - 如果被驱动表的JOIN列没有索引，每次查找都是全表扫描，成本 = O(驱动行数 × 被驱动行数)
// - 如果被驱动表的JOIN列有索引，每次查找是索引查找，成本 = O(驱动行数 × log(被驱动行数))
//
// 检查的JOIN列来源：
//  1. ON子句中的列：SELECT * FROM a JOIN b ON a.id = b.a_id
//  2. USING子句中的列：SELECT * FROM a JOIN b USING(id)
//
// 返回值：如果索引能优化JOIN，返回优化后的成本估算；否则返回nil
func evaluateJoinIndexBenefit(indexes []*db.VirtualIndex, table *explain.SQLAbstractTable,
	stats *db.TableStats) *JoinCost {

	if table == nil {
		return nil
	}

	// Get JOIN ON columns
	joinOn := table.GetJoinOn()
	var joinCols []string

	if joinOn != nil {
		joinCols = extractJoinColumns(joinOn.Expr)
	}

	// Get USING columns
	using := table.GetUsing()
	for _, col := range using {
		if col != nil {
			joinCols = append(joinCols, col.Name.L)
		}
	}

	if len(joinCols) == 0 {
		return nil
	}

	// Check if any virtual index can help with JOIN columns
	for _, idx := range indexes {
		if len(idx.Columns) == 0 {
			continue
		}
		leadingCol := idx.Columns[0]
		for _, joinCol := range joinCols {
			if leadingCol == joinCol {
				// This index can help with JOIN
				// Estimate the improvement
				var avgRowsPerKey float64 = 1.0
				if idx.Statistics.AvgRowsPerKey > 0 {
					avgRowsPerKey = idx.Statistics.AvgRowsPerKey
				}

				return &JoinCost{
					JoinMethod: JoinMethodNestedLoopJoin,
					OutputRows: int64(avgRowsPerKey),
					IOCost:     float64(idx.Statistics.TreeHeight) * MemoryBlockReadCost80,
					CPUCost:    avgRowsPerKey * RowEvaluateCost80,
					TotalCost:  float64(idx.Statistics.TreeHeight)*MemoryBlockReadCost80 + avgRowsPerKey*RowEvaluateCost80,
					Details:    fmt.Sprintf("Index %s can optimize JOIN on column %s", idx.Name, joinCol),
				}
			}
		}
	}

	return nil
}

// extractJoinColumns 从JOIN ON表达式中提取列名
//
// 递归遍历表达式树，收集所有列引用
// 支持复杂的ON条件，如：ON a.id = b.a_id AND a.status = b.status
func extractJoinColumns(expr ast.ExprNode) []string {
	cols := collections.NewSet[string]()
	extractJoinColumnsRecursion(expr, cols)
	return cols.Values()
}

func extractJoinColumnsRecursion(expr ast.ExprNode, colsMap *collections.Set[string]) {
	if expr == nil {
		return
	}

	switch e := expr.(type) {
	case *ast.ColumnNameExpr:
		colsMap.Add(e.Name.Name.L)

	case *ast.BinaryOperationExpr:
		extractJoinColumnsRecursion(e.L, colsMap)
		extractJoinColumnsRecursion(e.R, colsMap)

	case *ast.ParenthesesExpr:
		extractJoinColumnsRecursion(e.Expr, colsMap)
	}
}

// canIndexOptimizeOrderBy 检查是否有虚拟索引能够优化ORDER BY（避免filesort）
//
// 索引优化ORDER BY的原理：
// - B+树索引的叶子节点本身就是按key有序存储的
// - 如果ORDER BY的列顺序与索引的列前缀完全匹配，扫描索引就自然得到有序结果
// - 这样就可以避免额外的排序操作（filesort），显著降低成本
//
// 匹配规则：
// - ORDER BY列必须是索引列的前缀（从第一列开始连续匹配）
// - 所有ORDER BY列必须包含在索引前缀中
// - 排序方向也需要考虑（这里简化处理，假设都是ASC）
//
// 示例：
//   - 索引(a, b, c)，ORDER BY a, b → 可以优化
//   - 索引(a, b, c)，ORDER BY a, c → 不能优化（b被跳过）
//   - 索引(a, b)，ORDER BY a, b, c → 不能优化（索引列不够）
func canIndexOptimizeOrderBy(indexes []*db.VirtualIndex, orderBy *ast.OrderByClause,
	stats *db.TableStats) bool {

	if orderBy == nil || len(orderBy.Items) == 0 || len(indexes) == 0 {
		return false
	}

	// Extract ORDER BY columns in order
	var orderCols []string
	for _, item := range orderBy.Items {
		col := extractColumnName(item.Expr)
		if col == "" {
			return false // Can't optimize if non-column expressions
		}
		orderCols = append(orderCols, col)
	}

	// Check if any index's prefix matches the ORDER BY columns
	for _, idx := range indexes {
		if len(idx.Columns) < len(orderCols) {
			continue
		}

		match := true
		for i, col := range orderCols {
			if idx.Columns[i] != col {
				match = false
				break
			}
		}

		if match {
			return true
		}
	}

	return false
}

// canIndexOptimizeGroupBy 检查是否有虚拟索引能够优化GROUP BY（避免临时表）
//
// 索引优化GROUP BY的原理：
// - 如果索引列的前缀覆盖了所有GROUP BY列，扫描索引时相同分组的行会连续出现
// - 这样就可以流式处理分组，无需创建临时表来存储分组数据
// - 避免了临时表的创建和排序开销
//
// 匹配规则：
// - 索引的前缀列必须包含所有GROUP BY列
// - GROUP BY列的顺序不需要与索引完全一致（MySQL会重排序）
// - 但GROUP BY列必须都在索引的前缀部分
//
// EXPLAIN中的体现：
// - 无优化：Using temporary; Using filesort
// - 有优化：Using index（或无额外标记）
func canIndexOptimizeGroupBy(indexes []*db.VirtualIndex, groupBy *ast.GroupByClause,
	stats *db.TableStats) bool {

	if groupBy == nil || len(groupBy.Items) == 0 || len(indexes) == 0 {
		return false
	}

	// Extract GROUP BY columns
	groupCols := make(map[string]bool)
	for _, item := range groupBy.Items {
		col := extractColumnName(item.Expr)
		if col == "" {
			return false // Can't optimize if non-column expressions
		}
		groupCols[col] = true
	}

	// Check if any index's prefix covers all GROUP BY columns
	for _, idx := range indexes {
		if len(idx.Columns) < len(groupCols) {
			continue
		}

		// Check if index prefix contains all group columns
		covered := 0
		for i := 0; i < len(groupCols) && i < len(idx.Columns); i++ {
			if groupCols[idx.Columns[i]] {
				covered++
			}
		}

		if covered == len(groupCols) {
			return true
		}
	}

	return false
}

// maxNewIndex 返回两个int64值中的较大值
// 辅助函数，用于成本计算中的边界处理
func maxNewIndex(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// minFloat64 返回两个float64值中的较小值
// 辅助函数，用于成本计算中的比较操作
func minFloat64(a, b float64) float64 {
	return math.Min(a, b)
}

// ==============================================================================
// 子查询成本估算
// ==============================================================================

// estimateSubqueryCost80 估算WHERE或SELECT字段中的子查询成本
//
// MySQL 8.0 子查询执行策略：
//  1. 物化（Materialization）：子查询结果被缓存到临时表
//     - 适用于非相关子查询
//     - 成本 = 子查询执行成本 + 物化成本 + 查找成本
//  2. 半连接（Semi-join）：IN/EXISTS子查询转换为半连接
//     - 适用于特定条件下的IN/EXISTS子查询
//  3. 逐行执行（Row-by-row）：相关子查询对外层每行执行一次
//     - 成本 = 外层行数 × 子查询单次执行成本
//
// 参数：
//   - indexes: 虚拟索引列表
//   - subTable: 子查询的SQLAbstractTable
//   - tableStats: 所有表的统计信息
//   - outerRows: 外层查询估算的行数
//   - opts: 成本估算选项
func estimateSubqueryCost80(indexes []*db.VirtualIndex, subTable *explain.SQLAbstractTable,
	tableStats map[string]*db.TableStats, outerRows int64, opts *CostEstimateOptions) *SubqueryCost {

	if subTable == nil {
		return nil
	}

	subCost := &SubqueryCost{
		OuterRows: outerRows,
	}

	// 获取子查询表的统计信息
	subTableName := subTable.GetTableName()
	var subStats *db.TableStats
	if subTableName != nil {
		subStats = tableStats[subTableName.Name.L]
	}
	if subStats == nil {
		// 尝试查找任意统计信息
		for _, s := range tableStats {
			subStats = s
			break
		}
	}

	// 检测子查询类型和是否相关
	subCost.IsCorrelated = isCorrelatedSubquery(subTable)
	subCost.SubqueryType = detectSubqueryType(subTable)

	// 递归估算子查询内部的成本
	innerCost := EstimateCost80ForNewIndexWithOptions(indexes, subTable, tableStats, opts)
	subCost.InnerQueryCost = innerCost

	if innerCost != nil {
		subCost.SubqueryRows = innerCost.EstimatedRows
	} else if subStats != nil {
		subCost.SubqueryRows = subStats.TotalRows
	} else {
		subCost.SubqueryRows = 1000 // 默认估算
	}

	// 根据子查询类型和是否相关计算总成本
	if subCost.IsCorrelated {
		// 相关子查询：对外层每行执行一次
		subCost.Strategy = SubqueryStrategyRowByRow
		subCost.ExecutionCount = outerRows
		if innerCost != nil {
			subCost.IOCost = float64(outerRows) * innerCost.IOCost
			subCost.CPUCost = float64(outerRows) * innerCost.CPUCost
		} else {
			// 回退估算
			subCost.IOCost = float64(outerRows) * float64(subCost.SubqueryRows) * 0.051
			subCost.CPUCost = float64(outerRows) * float64(subCost.SubqueryRows) * RowEvaluateCost80
		}
		subCost.TotalCost = subCost.IOCost + subCost.CPUCost
		subCost.Details = fmt.Sprintf("Correlated subquery: executed %d times", outerRows)
	} else {
		// 非相关子查询：尝试物化
		subCost.Strategy = SubqueryStrategyMaterialization
		subCost.ExecutionCount = 1

		// 物化成本 = 执行子查询 + 创建临时表 + 写入数据
		if innerCost != nil {
			subCost.MaterializeCost = innerCost.TotalCost
		}
		// 临时表创建成本
		subCost.MaterializeCost += TempTableCreateCost80
		// 写入数据成本
		subCost.MaterializeCost += float64(subCost.SubqueryRows) * TempTableRowCost80

		// 查找成本（对于IN子查询，外层每行查找一次）
		if subCost.SubqueryType == SubqueryTypeIn {
			// 假设物化后建立哈希索引，查找成本很低
			subCost.LookupCost = float64(outerRows) * KeyCompareCost80
		} else if subCost.SubqueryType == SubqueryTypeExists {
			// EXISTS只需检查是否存在
			subCost.LookupCost = KeyCompareCost80
		}

		subCost.IOCost = subCost.MaterializeCost
		subCost.CPUCost = subCost.LookupCost
		subCost.TotalCost = subCost.IOCost + subCost.CPUCost
		subCost.Details = fmt.Sprintf("Materialized subquery: %d rows, lookup %d times",
			subCost.SubqueryRows, outerRows)
	}

	return subCost
}

// estimateSubTableCost80 估算subTables（JOIN或UNION子节点）的成本
//
// subTables可能是：
//  1. JOIN子节点 - 有joinOn或using
//  2. UNION子节点 - 没有joinOn和using
//
// 参数：
//   - indexes: 虚拟索引列表
//   - subTable: 子节点的SQLAbstractTable
//   - tableStats: 所有表的统计信息
//   - outerRows: 外层查询估算的行数
//   - opts: 成本估算选项
func estimateSubTableCost80(indexes []*db.VirtualIndex, subTable *explain.SQLAbstractTable,
	tableStats map[string]*db.TableStats, outerRows int64, opts *CostEstimateOptions) *SubqueryCost {

	if subTable == nil {
		return nil
	}

	subCost := &SubqueryCost{
		OuterRows: outerRows,
	}

	// 判断是JOIN还是UNION
	isJoin := subTable.GetJoinOn() != nil || len(subTable.GetUsing()) > 0

	// 获取子表的统计信息
	subTableName := subTable.GetTableName()
	var subStats *db.TableStats
	if subTableName != nil {
		subStats = tableStats[subTableName.Name.L]
	}

	// 递归估算子表的成本
	innerCost := EstimateCost80ForNewIndexWithOptions(indexes, subTable, tableStats, opts)
	subCost.InnerQueryCost = innerCost

	if innerCost != nil {
		subCost.SubqueryRows = innerCost.EstimatedRows
	} else if subStats != nil {
		subCost.SubqueryRows = subStats.TotalRows
	} else {
		subCost.SubqueryRows = 1000 // 默认估算
	}

	if isJoin {
		// JOIN子节点
		subCost.SubqueryType = SubqueryTypeDerived
		subCost.Strategy = SubqueryStrategySemiJoin

		if innerCost != nil {
			subCost.IOCost = innerCost.IOCost
			subCost.CPUCost = innerCost.CPUCost
			subCost.TotalCost = innerCost.TotalCost
		} else {
			// 回退估算
			subCost.IOCost = float64(subCost.SubqueryRows) * 0.051
			subCost.CPUCost = float64(subCost.SubqueryRows) * RowEvaluateCost80
			subCost.TotalCost = subCost.IOCost + subCost.CPUCost
		}

		// 检查是否有虚拟索引可以优化JOIN
		joinBenefit := evaluateJoinIndexBenefit(indexes, subTable, subStats)
		if joinBenefit != nil {
			// 如果新索引可以优化JOIN，调整成本
			subCost.Details = fmt.Sprintf("JOIN subtable: %d rows, %s",
				subCost.SubqueryRows, joinBenefit.Details)
		} else {
			subCost.Details = fmt.Sprintf("JOIN subtable: %d rows", subCost.SubqueryRows)
		}
	} else {
		// UNION子节点
		subCost.SubqueryType = SubqueryTypeDerived
		subCost.Strategy = SubqueryStrategyMaterialization

		if innerCost != nil {
			subCost.IOCost = innerCost.IOCost
			subCost.CPUCost = innerCost.CPUCost
			// UNION需要去重，增加排序成本
			subCost.TotalCost = innerCost.TotalCost + estimateSortCost80(subCost.SubqueryRows)
		} else {
			subCost.IOCost = float64(subCost.SubqueryRows) * 0.051
			subCost.CPUCost = float64(subCost.SubqueryRows) * RowEvaluateCost80
			subCost.TotalCost = subCost.IOCost + subCost.CPUCost + estimateSortCost80(subCost.SubqueryRows)
		}
		subCost.Details = fmt.Sprintf("UNION subtable: %d rows", subCost.SubqueryRows)
	}

	return subCost
}

// isCorrelatedSubquery 检查子查询是否为相关子查询
//
// 相关子查询的特征：
// - 子查询的WHERE条件引用了外层查询的列
// - 典型形式：WHERE inner.col = outer.col
//
// MySQL通过检查子查询中是否引用了外层表的列来判断
func isCorrelatedSubquery(subTable *explain.SQLAbstractTable) bool {
	if subTable == nil {
		return false
	}

	whereExpr := subTable.GetWhereExpr()
	if whereExpr == nil {
		return false
	}

	// 获取子查询自己的表名
	subTableName := ""
	if tn := subTable.GetTableName(); tn != nil {
		subTableName = tn.Name.L
	}
	subAsName := subTable.GetAsName()

	// 检查WHERE中的列是否引用了子查询表之外的表
	cols := make(map[string]bool)
	extractAllColumns80(whereExpr, cols)

	// 遍历WHERE中的列，检查是否有外层引用
	// 简化判断：如果有列带有表前缀且不是当前子查询的表，则可能是相关子查询
	return checkExternalColumnReference(whereExpr, subTableName, subAsName)
}

// checkExternalColumnReference 检查表达式中是否有外部列引用
func checkExternalColumnReference(expr ast.ExprNode, tableName, asName string) bool {
	if expr == nil {
		return false
	}

	switch e := expr.(type) {
	case *ast.ColumnNameExpr:
		// 如果列有表名前缀，且不是当前子查询的表
		if e.Name.Table.L != "" {
			if e.Name.Table.L != tableName && e.Name.Table.L != asName {
				return true
			}
		}
		return false

	case *ast.BinaryOperationExpr:
		return checkExternalColumnReference(e.L, tableName, asName) ||
			checkExternalColumnReference(e.R, tableName, asName)

	case *ast.ParenthesesExpr:
		return checkExternalColumnReference(e.Expr, tableName, asName)

	case *ast.PatternInExpr:
		if checkExternalColumnReference(e.Expr, tableName, asName) {
			return true
		}
		for _, item := range e.List {
			if checkExternalColumnReference(item, tableName, asName) {
				return true
			}
		}
		return false

	case *ast.BetweenExpr:
		return checkExternalColumnReference(e.Expr, tableName, asName) ||
			checkExternalColumnReference(e.Left, tableName, asName) ||
			checkExternalColumnReference(e.Right, tableName, asName)
	}

	return false
}

// detectSubqueryType 检测子查询类型
func detectSubqueryType(subTable *explain.SQLAbstractTable) SubqueryType {
	if subTable == nil {
		return SubqueryTypeScalar
	}

	// 通过AST节点的上下文判断子查询类型
	// 由于SQLAbstractTable不直接包含子查询类型信息，
	// 这里根据子查询的结构特征进行推断

	// 如果有LIMIT 1，可能是标量子查询
	if limit := subTable.GetLimit(); limit != nil {
		return SubqueryTypeScalar
	}

	// 如果SELECT只有一个字段，可能是标量或IN子查询
	if fields := subTable.GetFields(); fields != nil && len(fields.Fields) == 1 {
		// 默认假设是IN子查询（最常见的情况）
		return SubqueryTypeIn
	}

	// 默认返回标量类型
	return SubqueryTypeScalar
}
