package cost

import (
	"fmt"
	"math"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// Index Merge Union/Intersection 相关

// hasDifferentIndexes checks if candidates use different indexes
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

// determineIndexMergeType determines whether to use "union" or "sort_union"
func determineIndexMergeType(candidates []*IndexCandidate) string {
	for _, c := range candidates {
		if c == nil || !c.IsEquality {
			return "sort_union"
		}
	}
	return "union"
}

// isEqualityCondition checks if condition is equality-based
func isEqualityCondition(expr parser.ExprNode) bool {
	if expr == nil {
		return false
	}
	switch e := expr.(type) {
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpEQ {
			return true
		}
		if e.Op == parser.OpLogicAnd {
			return isEqualityCondition(e.L) && isEqualityCondition(e.R)
		}
		return false
	case *parser.ParenthesesExpr:
		return isEqualityCondition(e.Expr)
	case *parser.PatternInExpr:
		return !e.Not
	default:
		return false
	}
}

// log2NFact 计算 log2(n!) 使用 Stirling 近似公式
//
// MySQL 源码参考: sql/uniques.cc 第 376-408 行 log2_n_fact 函数
//
// Stirling 近似公式:
//
//	n! ≈ sqrt(2*π*n) * (n/e)^n
//
// 推导 log2(n!):
//
//	log2(n!) = log2(sqrt(2*π*n) * (n/e)^n)
//	         = log2(2*π*n)/2 + n*log2(n/e)
//	         = log2(2*π)/2 + log2(n)/2 + n*(log2(n) - log2(e))
//
// 其中 log2(e) = 1/ln(2) ≈ 1.4427 (即 math.Log2E)
func log2NFact(n float64) float64 {
	// 当 n <= 1 时，n! = 1，所以 log2(1) = 0
	// Stirling 近似在 n=1 时会产生小的负值，需要特殊处理
	if n <= 1 {
		return 0.0
	}
	log2N := math.Log2(n)
	// log2(2*π)/2 + log2(n)/2 + n*(log2(n) - log2(e))
	return math.Log2(2*math.Pi)/2 + log2N/2 + n*(log2N-math.Log2E)
}

// canUseIndexMergeIntersection Checks if Index Merge Intersection optimization can be used
//
// Index Merge Intersection is a MySQL index merge optimization strategy for multiple conditions connected by AND.
// When the WHERE clause contains multiple independent conditions and each condition can use a different index,
// MySQL can scan multiple indexes simultaneously and take the intersection of the results, thereby reducing the number of data rows that need to be accessed.
//
// Index Merge Intersection usage conditions (MySQL limitations):
//  1. All conditions must be equality conditions (=, IN). Range conditions (<, >, BETWEEN) are not supported (because range scans return results sorted by index key, not by primary key, making ordered intersection impossible)
//  2. Must use different indexes (no need for intersection on the same index)
//  3. Cannot be mixed with sort_union (sort_union requires additional sorting, incompatible with intersection)
//
// Return value:
//   - true: Can use Index Merge Intersection
//   - false: Does not meet usage conditions
//
// Reference: MySQL source code sql/range_optimizer/index_merge_plan.cc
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

	leftIdxName := left.Indexes[0].Index.Name
	rightIdxName := right.Indexes[0].Index.Name
	if leftIdxName == rightIdxName {
		return false
	}

	// 校验：不能与 sort_union 混合使用
	// sort_union 是用于 OR 条件的索引合并，需要对结果排序后去重
	// intersection 需要对有序的主键列表取交集，两者不兼容
	if left.IsIndexMerge && left.MergeType == "sort_union" {
		return false
	}
	if right.IsIndexMerge && right.MergeType == "sort_union" {
		return false
	}

	for _, c := range left.Indexes {
		if c == nil || !c.ROREligible {
			return false
		}
	}
	for _, c := range right.Indexes {
		if c == nil || !c.ROREligible {
			return false
		}
	}

	return true
}

// ==============================================================================
// Index Merge Union Cost
// ==============================================================================

// estimateIndexMergeUnionCost estimates the cost of the Index Merge Union access strategy.
//
// Index Merge Union is a MySQL optimizer access strategy used when the WHERE clause
// contains multiple conditions joined by OR. Each condition can utilize a different
// index, and the results are subsequently merged (de-duplicated).
//
// Parameters:
//   - candidates: A list of index candidates available for each OR branch (requires at least 2).
//   - totalSelectivity: The total selectivity of the OR conditions (the probability union of each branch's selectivity).
//   - estimatedRows: The estimated number of rows in the final result set.
func estimateIndexMergeUnionCost(ctx *CostContext, candidates []*IndexCandidate, tableInfo *db.TableInfo,
	totalSelectivity float64, estimatedRows int64) *QueryCost {

	if len(candidates) < 2 {
		return nil
	}

	cost := &QueryCost{
		AccessMethod:  AccessMethodIndexRangeScan,
		EstimatedRows: estimatedRows,
	}

	var indexNames []string
	var totalIOCost, totalCPUCost float64
	var totalRowsFromIndexes int64 // 从所有索引读取的总行数（合并前，包含重复）

	// 第一阶段：计算每个索引分支的成本
	for _, candidate := range candidates {
		indexNames = append(indexNames, candidate.Index.Name)

		// 计算该索引分支预估返回的行数
		branchRows := int64(float64(tableInfo.GetTableRows()) * candidate.Selectivity)
		if branchRows < 1 {
			branchRows = 1
		}
		totalRowsFromIndexes += branchRows

		// 索引树遍历成本：树高度 × 内存块读取成本
		// 这是从根节点到叶子节点的 B+Tree 遍历成本
		indexTreeCost := float64(candidate.Index.Statistics.TreeHeight) * ctx.Cost.MemoryBlockReadCost

		// 索引叶子页扫描成本（MySQL方式：按页计算）
		// 预估扫描的索引页数 = LeafPages × selectivity
		scanPages := math.Ceil(float64(candidate.Index.Statistics.LeafPages) * candidate.Selectivity)
		if scanPages < 1 {
			scanPages = 1
		}
		leafIOCost := scanPages * ctx.Cost.IOBlockReadCost

		totalIOCost += indexTreeCost + leafIOCost

		// CPU 成本：每行需要进行条件评估
		totalCPUCost += float64(branchRows) * ctx.Cost.RowEvaluateCost
	}

	// 第二阶段：计算合并去重成本
	//
	// MySQL 使用 Unique 类来实现 Index Merge 的去重操作，其成本计算参考:
	// sql/uniques.cc 第 527-622 行 Unique::get_use_cost 函数
	//
	// 成本组成:
	// 1. 树创建成本 (Tree creation cost):
	//    - 每次 Unique::put 操作需要 2*log2(n+1) 次比较（二叉树插入）
	//    - 总比较次数: 2*(log2(2) + log2(3) + ... + log2(N+1)) = 2*log2((N+1)!)
	//    - 成本: key_compare_cost(2 * log2(n!))
	//
	// 2. 合并成本 (Merge cost):
	//    - 当内存不足时，数据会溢出到磁盘，需要多轮合并
	//    - 每轮合并的比较成本: total_elements * log2(n_buffers)
	//    - 简化模型中，我们假设数据在内存中完成，只计算树创建成本
	//
	// 3. 读取结果成本 (Read result cost):
	//    - 遍历去重后的结果，这里简化处理
	//
	// 简化实现说明:
	// MySQL 完整实现考虑了内存溢出、多轮合并等复杂场景。
	// 这里采用简化模型，主要计算树创建的比较成本: 2 * log2(n!) * KeyCompareCost
	// 其中 log2(n!) 使用 Stirling 近似公式计算
	n := float64(totalRowsFromIndexes)
	mergeCost := 2 * log2NFact(n) * ctx.Cost.KeyCompareCost

	// 第三阶段：计算数据页访问成本
	// 合并去重后，需要根据主键回表获取完整行数据
	rowsPerPage := tableInfo.GetRowsPerPage()
	// 预估需要访问的数据页数（假设随机访问，每行可能在不同页）
	dataPages := int64(math.Ceil(float64(estimatedRows) / rowsPerPage))
	dataAccessCost := float64(dataPages) * ctx.Cost.MemoryBlockReadCost

	// 最终结果行的评估成本
	// 回表获取完整行数据后，还需要对这些行做最后一轮评估，例如：
	//   - 验证行确实满足 WHERE 条件
	//   - 应用其他可能未被索引覆盖的过滤条件
	//   - 准备返回结果
	evalCost := float64(estimatedRows) * ctx.Cost.RowEvaluateCost

	// ===== 汇总成本 =====
	// IO 成本 = 索引页扫描 IO + 数据页访问 IO
	cost.IOCost = totalIOCost + dataAccessCost
	// CPU 成本 = 索引行评估 + 合并排序 + 最终行评估
	cost.CPUCost = totalCPUCost + mergeCost + evalCost
	// 总成本 = IO + CPU（MySQL 方式，无额外固定开销）
	cost.TotalCost = cost.IOCost + cost.CPUCost

	// 设置访问方法描述
	mergeType := "Index Merge Union"
	cost.IndexUsed = fmt.Sprintf("%v", indexNames)
	cost.indexesUsed = append(cost.indexesUsed, indexNames...)
	cost.Details = fmt.Sprintf("%s (MySQL 8.0): %d indexes, %d rows from indexes, %d final rows",
		mergeType, len(candidates), totalRowsFromIndexes, estimatedRows)

	cost.Filtered = totalSelectivity * 100.0
	cost.RowsExaminedPerScan = totalRowsFromIndexes
	cost.RowsProducedPerJoin = estimatedRows

	// 如果全表扫描成本更低，则不推荐使用 Index Merge
	// tableScanCost := estimateTableScanCost80(ctx, tableInfo, totalSelectivity, estimatedRows)
	// if tableScanCost.TotalCost < cost.TotalCost {
	// 	return nil
	// }

	return cost
}

// ==============================================================================
// Index Merge Intersection Cost
// ==============================================================================

// estimateIndexMergeIntersectionCost estimates cost for Index Merge Intersection
func estimateIndexMergeIntersectionCost(ctx *CostContext, left, right *ExprCostResult, tableInfo *db.TableInfo,
	combinedSelectivity float64, estimatedRows int64) *QueryCost {

	if left == nil || right == nil || tableInfo == nil {
		return nil
	}

	candidates := make([]*IndexCandidate, 0, len(left.Indexes)+len(right.Indexes))
	candidates = append(candidates, left.Indexes...)
	candidates = append(candidates, right.Indexes...)
	return estimateIndexMergeIntersectionCandidates(ctx, candidates, tableInfo, combinedSelectivity, estimatedRows)
}

func estimateIndexMergeIntersectionCandidates(ctx *CostContext, candidates []*IndexCandidate, tableInfo *db.TableInfo,
	combinedSelectivity float64, estimatedRows int64) *QueryCost {
	if len(candidates) < 2 || tableInfo == nil {
		return nil
	}
	tableRows := tableInfo.GetTableRows()
	cost := &QueryCost{
		AccessMethod:  AccessMethodIndexRangeScan,
		EstimatedRows: estimatedRows,
	}

	var totalIOCost, totalCPUCost float64
	var indexNames []string

	for _, c := range candidates {
		if c == nil || c.Index == nil || !c.ROREligible {
			return nil
		}
		indexNames = append(indexNames, c.Index.Name)
		branchRows := int64(float64(tableRows) * c.Selectivity)
		if branchRows < 1 {
			branchRows = 1
		}
		totalIOCost += float64(c.Index.Statistics.TreeHeight) * ctx.Cost.MemoryBlockReadCost
		// 索引叶子页扫描成本（MySQL方式：按页计算）
		scanPages := math.Ceil(float64(c.Index.Statistics.LeafPages) * c.Selectivity)
		if scanPages < 1 {
			scanPages = 1
		}
		totalIOCost += scanPages * ctx.Cost.IOBlockReadCost
		// Intersection scans ordered row identifiers, not full table rows. The
		// per-entry CPU is therefore closer to key comparison than row evaluation.
		totalCPUCost += float64(branchRows) * ctx.Cost.KeyCompareCost
	}

	rowsFromIndexes := int64(0)
	for _, candidate := range candidates {
		rowsFromIndexes += int64(math.Max(float64(tableRows)*candidate.Selectivity, 1))
	}
	intersectCost := float64(rowsFromIndexes) * ctx.Cost.KeyCompareCost *
		(float64(len(candidates)-1) / float64(len(candidates)))

	rowsPerPage := tableInfo.GetRowsPerPage()
	dataPages := int64(math.Ceil(float64(estimatedRows) / rowsPerPage))
	dataAccessCost := float64(dataPages) * ctx.Cost.MemoryBlockReadCost

	cost.IOCost = totalIOCost + dataAccessCost
	cost.CPUCost = totalCPUCost + intersectCost + float64(estimatedRows)*ctx.Cost.RowEvaluateCost
	// 总成本 = IO + CPU（MySQL 方式，无额外固定开销）
	cost.TotalCost = cost.IOCost + cost.CPUCost

	cost.IndexUsed = fmt.Sprintf("%v", indexNames)
	cost.indexesUsed = append(cost.indexesUsed, indexNames...)
	cost.Details = fmt.Sprintf("Index Merge Intersection (MySQL 8.0): %v, %d-way, %d final rows",
		indexNames, len(candidates), estimatedRows)

	cost.Filtered = combinedSelectivity * 100.0
	cost.RowsExaminedPerScan = rowsFromIndexes
	cost.RowsProducedPerJoin = estimatedRows

	return cost
}

// estimateIndexMergeUnionOfIntersections prices an OR whose individual DNF
// branches may themselves be ROR intersections. MySQL calls this a
// union-of-intersections plan. Each branch produces rowids; the outer Unique
// stage performs one de-duplication and one final clustered-row fetch.
func estimateIndexMergeUnionOfIntersections(ctx *CostContext, branches []*ConjunctCostResult,
	tableInfo *db.TableInfo, totalSelectivity float64, estimatedRows int64) *QueryCost {
	if len(branches) < 2 || tableInfo == nil {
		return nil
	}
	var indexNames []string
	var branchRows int64
	var branchIO, branchCPU float64
	for _, branch := range branches {
		if branch == nil || !branch.CanUseIndex || branch.Cost == nil {
			return nil
		}
		branchRows += maxInt64(branch.Cost.RowsExaminedPerScan, 1)
		branchIO += branch.Cost.IOCost
		branchCPU += branch.Cost.CPUCost
		indexNames = append(indexNames, branch.Cost.indexesUsed...)
	}
	if len(indexNames) < 2 {
		return nil
	}
	// Branch intersection costs include their own final row fetch. Remove a
	// conservative in-memory approximation before charging the single outer fetch.
	branchIO = math.Max(branchIO-float64(estimatedRows)*ctx.Cost.MemoryBlockReadCost*0.5, 0)
	uniqueCost := 2 * log2NFact(float64(branchRows)) * ctx.Cost.KeyCompareCost
	dataPages := secondaryLookupPages(tableInfo, int64(estimatedRows), 0.75)
	dataCost := pageReadCost(ctx, dataPages, tableInfo.GetDataLength(), tableInfo.GetBufferPoolSize())
	cost := &QueryCost{
		AccessMethod: AccessMethodIndexRangeScan, EstimatedRows: estimatedRows,
		RowsExaminedPerScan: branchRows, RowsProducedPerJoin: estimatedRows,
		Filtered: totalSelectivity * 100,
	}
	cost.IOCost = branchIO + dataCost
	cost.CPUCost = branchCPU + uniqueCost + float64(estimatedRows)*ctx.Cost.RowEvaluateCost
	cost.TotalCost = cost.IOCost + cost.CPUCost
	cost.indexesUsed = uniqueCostStrings(indexNames)
	cost.IndexUsed = fmt.Sprintf("%v", cost.indexesUsed)
	cost.Details = fmt.Sprintf("Index Merge Union-of-Intersections (MySQL 8.0): %d branches, indexes=%v, %d final rows",
		len(branches), cost.indexesUsed, estimatedRows)
	return cost
}
