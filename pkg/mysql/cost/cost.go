package cost

import (
	"fmt"
	"math"
	"slices"
	"strconv"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

// 成本计算核心

//   ┌────────────┬────────────────────────┬───────────────────────┐
//   │    因素     │     MySQL 实际实现      │     当前代码实现        │
//   ├────────────┼────────────────────────┼───────────────────────┤
//   │ 行数估算    │ Index Dive + Histogram │ Index Dive + Histogram │
//   ├────────────┼────────────────────────┼───────────────────────┤
//   │ 聚簇因子    │ 从统计信息获取            │ 基于 selectivity 估算  │
//   ├────────────┼────────────────────────┼───────────────────────┤
//   │ MRR 优化    │ 考虑 + 动态启用          │ 未考虑                 │
//   ├────────────┼────────────────────────┼───────────────────────┤
//   │ ICP 下推    │ 减少回表成本             │ 未考虑                │
//   ├────────────┼────────────────────────┼───────────────────────┤
//   │ 覆盖索引     │ 回表成本为 0            │ 总是计算回表            │
//   ├────────────┼────────────────────────┼───────────────────────┤
//   │ Range 类型  │ 细分多种                │ 仅分 equality/range    │
//   ├────────────┼────────────────────────┼───────────────────────┤
//   │ 成本参数     │ 可配置                 │ 硬编码                │
//   └────────────┴────────────────────────┴───────────────────────┘

// CostEstimateOptions 成本估算选项
type CostEstimateOptions struct {
	// IncludeSubqueryCost 是否计算子查询的成本
	// 默认为false，不计算子查询成本
	IncludeSubqueryCost  bool
	IncludeJoinCost      bool
	IncludeSortGroupCost bool
	PriorVirtualIndex    bool
}

// DefaultCostEstimateOptions 返回默认的成本估算选项
func DefaultCostEstimateOptions() *CostEstimateOptions {
	return &CostEstimateOptions{
		IncludeSubqueryCost: false,
	}
}

type TableInfoMap struct {
	TableInfos map[string]*db.TableInfo
}

func (tim *TableInfoMap) Len() int {
	return len(tim.TableInfos)
}

func (tim *TableInfoMap) GetTableStat(tableName string) *db.TableStats {
	ti := tim.TableInfos[tableName]
	if ti != nil {
		return ti.Stats
	}
	return nil
}

func (tim *TableInfoMap) GetTableInfo(tableName string) *db.TableInfo {
	ti := tim.TableInfos[tableName]
	if ti != nil {
		return ti
	}
	return nil
}

func (tim *TableInfoMap) GetTableInfoByName(tableNameO, tableNameL string) *db.TableInfo {
	ti := tim.TableInfos[tableNameO]
	if ti != nil {
		return ti
	}
	return tim.TableInfos[tableNameL]
}

// IndexCandidate represents an index that can be used for a condition branch
type IndexCandidate struct {
	Index       *db.VirtualIndex
	Selectivity float64
	Condition   parser.ExprNode
	IsEquality  bool // true for equality lookups (=, IN), false for range scans (>, <, BETWEEN)
}

// ExprCostResult represents the cost estimation result for an expression subtree
type ExprCostResult struct {
	AccessMethod AccessMethod
	Indexes      []*IndexCandidate
	Cost         *QueryCost
	Selectivity  float64
	CanUseIndex  bool
	IsIndexMerge bool
	MergeType    string
	IsEquality   bool // true if all index accesses are equality lookups
}

// EstimateCost80ForNewIndex
// 函数用来估算如果创建和使用新索引后的查询成本
// 参数说明：
//   - indexes: 准备创建的不存在的新索引
//   - table: 查询的抽象语法树
//   - tableStats: 表的统计信息
//   - opts: 成本估算选项，如果为nil则使用默认选项
func EstimateCost80ForNewIndex(ctx *db.DBContext, vIndexes []*db.VirtualIndex, table *explain.VirtualTable,
	tableInfo TableInfoMap, opts *CostEstimateOptions) *QueryCost {

	costCtx := NewCostContext(ctx)
	if table == nil || tableInfo.Len() == 0 || len(vIndexes) == 0 {
		return &QueryCost{}
	}

	// 获取表统计信息
	tableName := table.GetTable()
	if tableName == nil {
		return &QueryCost{}
	}

	indexes := make([]*db.VirtualIndex, len(vIndexes))
	copy(indexes, vIndexes)

	return estimateCost80ForNewIndex(costCtx, indexes, table, tableInfo, opts)
}

func EstimateCost80ForAllIndex(ctx *db.DBContext, vIndexes []*db.VirtualIndex, table *explain.VirtualTable,
	tableInfo TableInfoMap, opts *CostEstimateOptions) *QueryCost {

	costCtx := NewCostContext(ctx)

	if table == nil || tableInfo.Len() == 0 || len(vIndexes) == 0 {
		return &QueryCost{}
	}

	// 获取表统计信息
	tableName := table.GetTable()
	if tableName == nil {
		return &QueryCost{}
	}

	indexes := make([]*db.VirtualIndex, len(vIndexes))
	copy(indexes, vIndexes)

	// 从统计信息Map中查找对应表的统计信息
	tinfo := tableInfo.GetTableInfoByName(tableName.Name.O, tableName.Name.L)
	if tinfo != nil {
		indexes = append(indexes, db.TableIndexesInfo2VirtualIndexes(tinfo.Indexes)...)
	}

	return estimateCost80ForNewIndex(costCtx, indexes, table, tableInfo, opts)
}

func estimateCost80ForNewIndex(ctx *CostContext, indexes []*db.VirtualIndex, table *explain.VirtualTable,
	tableInfo TableInfoMap, opts *CostEstimateOptions) *QueryCost {
	if opts == nil {
		opts = DefaultCostEstimateOptions()
	}
	cost := &QueryCost{
		JoinCosts: make([]JoinCost, 0),
	}

	// 获取表统计信息
	tableName := table.GetTable()

	// 从统计信息Map中查找对应表的统计信息
	tinfo := tableInfo.GetTableInfoByName(tableName.Name.O, tableName.Name.L)
	if tinfo != nil {

		// 评估所有虚拟索引，找到最佳访问方法。考虑Index Merge（Union和Intersection）
		bestCost := evaluateBestIndexAccessCost(ctx, indexes, table.GetWhereDNF(), table.GetWhereExpr(), tinfo)
		if bestCost != nil {
			cost = bestCost
		}

		if !opts.PriorVirtualIndex || bestCost == nil { // 尽量使用虚拟索引，
			// 没有索引可用，估算全表扫描成本
			selectivity := estimateExprTreeSelectivity(table.GetWhereExpr(), tinfo)
			estimatedRows := int64(math.Max(float64(tinfo.GetTableRows())*selectivity, 1.0))
			tableScanCost := estimateTableScanCost80(ctx, tinfo, selectivity, estimatedRows)
			if cost.TotalCost == 0 || tableScanCost.TotalCost < cost.TotalCost {
				cost = tableScanCost
			}
		}
	}

	// 只有当选项启用时才计算子查询成本
	if opts.IncludeSubqueryCost {
		cost = estimateTableSubqueryCost80(ctx, table, indexes, tableInfo, cost, opts)
	}

	// 评估JOIN优化
	// 检查是否有虚拟索引能加速ON/USING列的连接
	if opts.IncludeJoinCost && table.JoinFields.Len() > 0 && tinfo != nil {
		joinCost := evaluateJoinIndexBenefit(ctx, indexes, table, tableInfo, opts)
		if joinCost != nil {
			cost.JoinCosts = append(cost.JoinCosts, *joinCost)
		}
		for _, cost := range cost.JoinCosts {
			cost.TotalCost += cost.TotalCost
		}
	}

	if opts.IncludeSortGroupCost && tinfo != nil && (table.GroupFields.Len() > 0 || table.OrderFields.Len() > 0) {
		cost = estimateSortGroupCost80(ctx, table, indexes, tableInfo, cost, tinfo)
	}

	return cost
}

func estimateSortGroupCost80(ctx *CostContext, table *explain.VirtualTable, indexes []*db.VirtualIndex,
	tableInfo TableInfoMap, cost *QueryCost, tinfo *db.TableInfo) *QueryCost {

	sortBufferSize := getSortBufferSize(ctx.DB)
	sortBufferRows := calcSortBufferRows(sortBufferSize, int64(tinfo.GetRowsPerPage()))

	//  有子表，暂时不考虑索引带来的优化
	estimateSort := table.OrderFields.HasExpr()
	estimateGroup := table.GroupFields.HasExpr()
	sameGroupOrder := table.OrderGroupSameColumns()
	if len(table.Children) > 0 || len(cost.indexesUsed) > 1 { // 只要有子表，就要分组和排序，不够严谨
		estimateGroup = table.GroupFields.Len() > 0
		// 有排序需求，且排序列和分组列不一样
		estimateSort = table.OrderFields.Len() > 0 && !sameGroupOrder
	} else if estimateGroup && !sameGroupOrder {
		estimateSort = true
	}

	if estimateGroup {
		cost.GroupCost = estimateGroupCost80(ctx, cost.EstimatedRows, sortBufferRows)
		cost.TotalCost += cost.GroupCost
		cost.NeedsGrouping = true
	}
	if estimateSort {
		// 分组后数据量减少，排序应使用分组后的行数
		sortRows := cost.EstimatedRows
		if estimateGroup {
			sortRows = estimateGroupedRows(table, tinfo, cost.EstimatedRows)
		}
		cost.SortCost = estimateSortCost80(ctx, sortRows, sortBufferRows)
		cost.TotalCost += cost.SortCost
		cost.NeedsSorting = true
	}
	if estimateGroup || estimateSort {
		return cost
	}

	// 检查是否可以通过索引来分组、排序

	matchedIndexes := []*db.VirtualIndex{}
	unmatchedIndexes := []*db.VirtualIndex{}
	for _, tableIdx := range indexes {
		if len(cost.MatchedIndexes()) > 0 && slices.Contains(cost.MatchedIndexes(), tableIdx.Name) {
			matchedIndexes = append(matchedIndexes, tableIdx)
		} else {
			unmatchedIndexes = append(unmatchedIndexes, tableIdx)
		}
	}

	// 评估GROUP BY优化
	// 检查是否有虚拟索引或现有索引能避免分组
	if table.GroupFields.Len() > 0 {
		// 先检查已匹配where的索引
		groupOptimized := indexCanOptimizeOrderGroup(matchedIndexes, table, table.GroupFields, tableInfo)
		if len(groupOptimized) > 0 {
			cost.NeedsGrouping = false
			cost.GroupCost = 0
			cost.Details += " (GROUP BY optimized by index)"
		} else {
			// GROUP BY 排序的成本
			groupCost := estimateGroupCost80(ctx, cost.EstimatedRows, sortBufferRows)
			tableScanTotalCost := cost.TotalCost + groupCost

			// 如果当前是全表扫描，比较全表扫描加上排序成本 和 索引避免排序的成本，
			if cost.AccessMethod == AccessMethodTableScan {
				groupOptimized := indexCanOptimizeOrderGroup(unmatchedIndexes, table, table.GroupFields, tableInfo)
				if len(groupOptimized) > 0 {
					// 计算使用索引访问的成本（索引已经排序，GROUP BY 不需要额外成本）
					for _, idx := range groupOptimized {
						// 计算使用该索引进行 ref/range 访问的成本
						selectivity := cost.Filtered / 100.0
						if selectivity <= 0 {
							selectivity = 0.33 // 默认估算
						}
						estimatedRows := int64(math.Max(float64(tinfo.GetTableRows())*selectivity, 1))
						// 传入 skipTableScanCompare=1 跳过全表扫描比较，因为我们要比较的是整体成本, 能够匹配上索引，则是covering index
						coveringIndex := isCoveringIndex(table, idx)
						idxCost := estimateIndexScanCost80(ctx, idx, tinfo, selectivity, estimatedRows, coveringIndex)

						// @TODO 选最优索引？覆盖索引

						// 如果索引成本（不含 GROUP BY）比全表扫描+GROUP BY 更低
						if idxCost != nil && idxCost.TotalCost < tableScanTotalCost {
							cost = idxCost
							cost.NeedsGrouping = false
							cost.GroupCost = 0
							cost.Details += " (GROUP BY optimized by index)"
							break
						}
					}
				} else {
					cost.GroupCost = groupCost
					cost.TotalCost += cost.GroupCost
					cost.NeedsGrouping = true
				}
			} else {
				cost.GroupCost = groupCost
				cost.TotalCost += cost.GroupCost
				cost.NeedsGrouping = true
			}
		}
	}

	// 评估ORDER BY优化
	// 检查是否有虚拟索引或现有索引能避免filesort
	if table.OrderFields.Len() > 0 {
		if table.GroupFields.Len() > 0 {
			// 检查order by 和group by是否列都一样
			if !sameGroupOrder {
				// 分组后数据量减少，排序应使用分组后的行数
				sortRows := estimateGroupedRows(table, tinfo, cost.EstimatedRows)
				cost.SortCost = estimateSortCost80(ctx, sortRows, sortBufferRows)
				cost.TotalCost += cost.SortCost
				cost.NeedsSorting = true
				return cost
			}
			return cost
		}

		// 先检查已匹配where的索引
		orderOptimized := indexCanOptimizeOrderGroup(matchedIndexes, table, table.OrderFields, tableInfo)
		if len(orderOptimized) > 0 {
			cost.NeedsSorting = false
			cost.SortCost = 0
			cost.Details += " (ORDER BY optimized by index)"
		} else {
			// 计算全表扫描 + ORDER BY 排序的成本
			sortCost := estimateSortCost80(ctx, cost.EstimatedRows, sortBufferRows)
			tableScanTotalCost := cost.TotalCost + sortCost

			// 如果当前是全表扫描，比较全表扫描加上排序成本 和 索引避免排序的成本，
			if cost.AccessMethod == AccessMethodTableScan {
				orderOptimized := indexCanOptimizeOrderGroup(unmatchedIndexes, table, table.OrderFields, tableInfo)
				if len(orderOptimized) > 0 {
					// 计算使用索引访问的成本（索引已经排序，ORDER BY 不需要额外成本）
					for _, idx := range orderOptimized {
						// 计算使用该索引进行 ref/range 访问的成本
						selectivity := cost.Filtered / 100.0
						if selectivity <= 0 {
							selectivity = 0.33 // 默认估算
						}
						estimatedRows := int64(math.Max(float64(tinfo.GetTableRows())*selectivity, 1))
						// 传入 skipTableScanCompare=1 跳过全表扫描比较，因为我们要比较的是整体成本
						coveringIndex := isCoveringIndex(table, idx)
						idxCost := estimateIndexScanCost80(ctx, idx, tinfo, selectivity, estimatedRows, coveringIndex)

						// @TODO 选最优索引？覆盖索引

						// 如果索引成本（不含 ORDER BY）比全表扫描+ORDER BY 更低
						if idxCost != nil && idxCost.TotalCost < tableScanTotalCost {
							cost = idxCost
							cost.NeedsSorting = false
							cost.SortCost = 0
							cost.Details += " (ORDER BY optimized by index)"
							break
						}
					}
				} else {
					cost.SortCost = sortCost
					cost.TotalCost += cost.SortCost
					cost.NeedsSorting = true
				}
			} else {
				cost.SortCost = sortCost
				cost.TotalCost += cost.SortCost
				cost.NeedsSorting = true
			}
		}
	}

	return cost
}

func estimateTableSubqueryCost80(ctx *CostContext,
	table *explain.VirtualTable,
	vIndexes []*db.VirtualIndex,
	tableInfo TableInfoMap, cost *QueryCost, opts *CostEstimateOptions) *QueryCost {
	// 评估WHERE子查询成本
	for _, whereSub := range table.WhereSubs {
		subCost := estimateSubqueryCost80(ctx, table, vIndexes, whereSub, tableInfo, cost.EstimatedRows, opts)
		if subCost != nil {
			cost.SubqueryCosts = append(cost.SubqueryCosts, *subCost)
			cost.TotalSubqueryCost += subCost.TotalCost
		}
	}

	// 评估SELECT字段中的子查询成本
	for _, fieldSub := range table.SelectSubs {
		subCost := estimateSubqueryCost80(ctx, table, vIndexes, fieldSub, tableInfo, cost.EstimatedRows, opts)
		if subCost != nil {
			// SELECT字段中的标量子查询对每行执行一次
			subCost.SubqueryType = SubqueryTypeScalar
			cost.SubqueryCosts = append(cost.SubqueryCosts, *subCost)
			cost.TotalSubqueryCost += subCost.TotalCost
		}
	}

	// 评估subTables成本（UNION子节点）
	if table.JoinFields.Len() == 0 {
		for _, subTable := range table.Children {
			subCost := estimateSubTableCost80(ctx, vIndexes, subTable, tableInfo, cost.EstimatedRows, opts)
			if subCost != nil {
				cost.SubqueryCosts = append(cost.SubqueryCosts, *subCost)
				cost.TotalSubqueryCost += subCost.TotalCost
			}
		}
	}
	cost.TotalCost += cost.TotalSubqueryCost

	return cost
}

// getSortBufferSize 获取 sort_buffer_size 配置值（字节数）
func getSortBufferSize(ctx *db.DBContext) int64 {
	if ctx == nil {
		return defaultSortBufferSize80
	}

	sortBufferSize, err := ctx.GetSystemVariable(db.SysVarSortBufferSize)
	if err != nil {
		return defaultSortBufferSize80
	}
	size, err := strconv.ParseInt(sortBufferSize, 10, 64)
	if err != nil || size <= 0 {
		return defaultSortBufferSize80
	}
	return size
}

// calcSortBufferRows 计算 sort buffer 能容纳的行数
func calcSortBufferRows(sortBufferSize int64, rowSize int64) int64 {
	if sortBufferSize <= 0 {
		sortBufferSize = defaultSortBufferSize80
	}
	if rowSize <= 0 {
		rowSize = estimatedSortRowSize80
	}
	rows := sortBufferSize / rowSize
	if rows <= 0 {
		return defaultSortBufferRows80
	}
	return rows
}

// evaluateBestIndexAccessCost 评估所有索引并返回最佳访问成本
func evaluateBestIndexAccessCost(ctx *CostContext, indexes []*db.VirtualIndex,
	whereDNF *explain.DNFResult,
	whereExpr parser.ExprNode, tableInfo *db.TableInfo) *QueryCost {
	if len(indexes) == 0 || whereDNF == nil {
		return nil
	}

	// 如果 DNF 溢出，回退
	if whereDNF.Overflow {
		if whereExpr == nil {
			return nil
		}
		return evaluateBestIndexAccessCostTree(ctx, indexes, whereExpr, tableInfo)
	}

	// 对每个 Conjunct（AND 组）整体匹配索引
	conjunctResults := make([]*ConjunctCostResult, 0, len(whereDNF.Conjuncts))
	for _, conj := range whereDNF.Conjuncts {
		result := evaluateConjunctIndexAccess(ctx, conj, indexes, tableInfo)
		conjunctResults = append(conjunctResults, result)
	}

	// 对多个 Conjuncts (OR 连接) 考虑 Index Merge Union
	if len(conjunctResults) == 1 {
		result := conjunctResults[0]
		if result.CanUseIndex && result.Cost != nil {
			return result.Cost
		}
		return nil
	}

	// 4. 多个 Conjuncts (OR)：考虑 Index Merge Union
	return evaluateORConjunctsCost(ctx, conjunctResults, tableInfo)
}

// evaluateORConjunctsCost 评估 OR 连接的多个 Conjuncts 的成本
//
// 1. 如果所有 conjuncts 都能使用索引，考虑 Index Merge Union
// 2. 否则，选择成本最低的单一访问方式
func evaluateORConjunctsCost(ctx *CostContext, conjunctResults []*ConjunctCostResult,
	tableInfo *db.TableInfo) *QueryCost {
	if len(conjunctResults) == 0 {
		return nil
	}

	// 检查是否所有 conjuncts 都能使用索引
	allCanUseIndex := true
	var allCandidates []*IndexCandidate
	var combinedSelectivity float64 = 0

	for _, result := range conjunctResults {
		if !result.CanUseIndex {
			allCanUseIndex = false
		} else if result.BestIndex != nil {
			allCandidates = append(allCandidates, result.BestIndex)
		}
		// OR 的 selectivity: P(A OR B) = P(A) + P(B) - P(A)*P(B)
		combinedSelectivity = combinedSelectivity + result.FinalSelectivity -
			combinedSelectivity*result.FinalSelectivity
	}

	if combinedSelectivity > 1.0 {
		combinedSelectivity = 1.0
	}

	tableRows := tableInfo.GetTableRows()
	estimatedRows := int64(float64(tableRows) * combinedSelectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	// 如果所有 conjuncts 都能使用索引，考虑 Index Merge Union
	if allCanUseIndex && len(allCandidates) >= 2 && hasDifferentIndexes(allCandidates) {
		mergeType := determineIndexMergeType(allCandidates)
		mergeCost := estimateIndexMergeUnionCost(ctx, allCandidates, tableInfo,
			combinedSelectivity, estimatedRows)

		if mergeType == "sort_union" && mergeCost != nil {
			sortBufferSize := getSortBufferSize(ctx.DB)
			sortBufferRows := calcSortBufferRows(sortBufferSize, int64(tableInfo.GetRowsPerPage()))
			sortCost := estimateSortCost80(ctx, estimatedRows, sortBufferRows)
			mergeCost.TotalCost += sortCost
			mergeCost.CPUCost += sortCost
		}

		if mergeCost != nil {
			return mergeCost
		}
	}

	// 所有 OR 分支使用同一索引：单索引多范围扫描
	// 不需要 Index Merge，直接作为同一索引上的多范围 range scan 估算成本
	if allCanUseIndex && len(allCandidates) >= 1 && !hasDifferentIndexes(allCandidates) {
		idx := allCandidates[0].Index
		if idx != nil {
			// 合并索引选择率: P(A∪B) = P(A) + P(B) - P(A)*P(B)
			var combinedIndexSelectivity float64
			for _, c := range allCandidates {
				combinedIndexSelectivity = combinedIndexSelectivity + c.Selectivity -
					combinedIndexSelectivity*c.Selectivity
			}
			if combinedIndexSelectivity > 1.0 {
				combinedIndexSelectivity = 1.0
			}

			// 索引扫描行数（基于索引选择率）
			indexRows := int64(math.Max(float64(tableRows)*combinedIndexSelectivity, 1))

			// isEquality: 所有分支均为等值条件时才为 true
			isEquality := true
			for _, c := range allCandidates {
				if !c.IsEquality {
					isEquality = false
					break
				}
			}

			// 每个 OR 分支贡献至少一个范围
			cost := estimateSingleIndexCost80(ctx, idx, tableInfo,
				combinedIndexSelectivity, indexRows, isEquality, len(allCandidates))
			if cost != nil {
				// 最终行数基于 combinedSelectivity（含过滤），而非索引选择率
				cost.EstimatedRows = estimatedRows
				cost.RowsProducedPerJoin = estimatedRows
				return cost
			}
		}
	}

	return nil
}

// estimateInMemoryBuffer estimates what fraction of the table/index is in memory buffer.
//
// ============================================================================
// MySQL Implementation (handler.cc:5973-6028)
// ============================================================================
//   - If table_size < 20% of buffer: fully cached (returns 1.0)
//   - If table_size > buffer: not cached (returns 0.0)
//   - Otherwise: linear interpolation between 0.0 and 1.0
//
// ============================================================================
// This Implementation
// ============================================================================
// Replicates MySQL's heuristic when storage engine doesn't provide
// actual memory statistics. bufferPoolSize can be obtained from
// innodb_buffer_pool_size system variable.
func estimateInMemoryBuffer(tableIndexSize int64, bufferPoolSize int64) float64 {
	// TableIndexInMemoryLimit80 - 表被认为完全缓存在内存中的相对大小上限
	// MySQL: table_index_in_memory_limit = 0.2 (handler.cc)
	TableIndexInMemoryLimit80 := 0.2

	if tableIndexSize <= 0 {
		return 1.0 // Empty table is fully "cached"
	}

	if bufferPoolSize <= 0 {
		bufferPoolSize = defaultMemoryBufferSize80
	}
	percentOfMem := float64(tableIndexSize) / float64(bufferPoolSize)

	if percentOfMem < TableIndexInMemoryLimit80 {
		// Less than 20% of buffer: fully cached
		return 1.0
	} else if percentOfMem > 1.0 {
		// Larger than buffer: not cached
		return 0.0
	} else {
		// Linear interpolation
		// in_mem_est = 1.0 - (percent_of_mem - 0.2) / (1.0 - 0.2)
		return 1.0 - (percentOfMem-TableIndexInMemoryLimit80)/(1.0-TableIndexInMemoryLimit80)
	}
}

// pageReadCost calculates the cost of reading pages considering memory vs disk.
//
// MySQL Implementation (opt_costmodel.cc:79-93):
//
//	cost = buffer_block_read_cost(pages_in_mem) + io_block_read_cost(pages_on_disk)
//
// Parameters:
//   - pages: number of pages to read
//   - dataFileLength: total data file size in bytes
//   - bufferPoolSize: InnoDB buffer pool size from innodb_buffer_pool_size
func pageReadCost(ctx *CostContext, pages float64, dataFileLength int64, bufferPoolSize int64) float64 {
	inMem := estimateInMemoryBuffer(dataFileLength, bufferPoolSize)
	pagesInMem := pages * inMem
	pagesOnDisk := pages - pagesInMem
	if pagesOnDisk < 0 {
		pagesOnDisk = 0
	}

	// bufferBlockReadCost returns the cost of reading blocks from memory buffer.
	// Reference: Cost_model_table::buffer_block_read_cost in opt_costmodel.h:320-325
	bufferCost := pagesInMem * ctx.Cost.MemoryBlockReadCost

	// ioBlockReadCost returns the cost of reading blocks from disk.
	// Reference: Cost_model_table::io_block_read_cost in opt_costmodel.h:304-309
	ioBlockReadCost := pagesOnDisk * ctx.Cost.IOBlockReadCost

	return bufferCost + ioBlockReadCost
}

// estimateSingleIndexCost80 calculates cost for using a single index
// isEquality: true for equality lookups (col = val, col IN (...)), false for range scans
// inRanges: number of ranges from IN condition expansion (default 1 for no IN)
// indexSelectivity 表示通过索引扫描需要读取的行数比例
func estimateSingleIndexCost80(ctx *CostContext, index *db.VirtualIndex, tableInfo *db.TableInfo,
	indexSelectivity float64, estimatedRows int64, isEquality bool, inRanges ...int) *QueryCost {
	// 获取 IN 展开的范围数，默认为 1
	numRanges := 1
	if len(inRanges) > 0 && inRanges[0] > 1 {
		numRanges = inRanges[0]
	}

	cost := &QueryCost{
		AccessMethod:  AccessMethodIndexRangeScan,
		IndexUsed:     index.Name,
		indexesUsed:   []string{index.Name},
		EstimatedRows: estimatedRows,
		JoinCosts:     make([]JoinCost, 0),
	}

	// Check for const access
	// Threshold: selectivity < 0.001 (0.1%)
	// Rationale: For unique/primary key lookups with very low selectivity,
	// MySQL uses "const" access type which reads exactly one row.
	// The 0.001 threshold ensures this optimization applies only when
	// the lookup is expected to return at most 1 row (1/1000 or less).
	// This matches MySQL's "eq_ref" or "const" access method behavior.
	if (index.IsUnique || index.IsPrimary) && indexSelectivity < 0.001 {
		cost.AccessMethod = AccessMethodConstRow
		indexTraversalCost := float64(index.GetStatistics().GetTreeHeight()) * ctx.Cost.MemoryBlockReadCost
		dataPageReadCost := 1.0 * ctx.Cost.MemoryBlockReadCost
		cost.IOCost = indexTraversalCost + dataPageReadCost
		cost.CPUCost = ctx.Cost.RowEvaluateCost
		cost.TotalCost = cost.IOCost + cost.CPUCost
		cost.Details = fmt.Sprintf("Const access (MySQL 8.0) on %s", index.Name)
	} else {
		// Index access cost varies by type:
		// - Equality lookup (ref): MySQL cost ~0.12 per row
		//   - Single B-tree traversal, well-cached, sequential leaf access
		// - Range scan: MySQL cost ~0.45 per row
		//   - Multiple leaf pages, random I/O for row lookup

		// 1. Index tree traversal cost (B-tree descent)
		indexTreeTraversalCost := float64(index.GetStatistics().GetTreeHeight()) * ctx.Cost.MemoryBlockReadCost

		var rowLookupCost float64

		// Get data file length for memory estimation
		dataFileLength := tableInfo.GetDataLength()
		if dataFileLength <= 0 {
			dataFileLength = tableInfo.GetTotalPages() * tableInfo.GetPageConfig().GetPageSize()
			if dataFileLength <= 0 {
				dataFileLength = tableInfo.GetPageConfig().GetPageSize()
			}
		}

		bufferPoolSize := tableInfo.GetStats().GetBufferPoolSize()

		//  MySQL 二级索引回表成本计算 ： (rows + ranges) × page_read_cost(1.0)
		// (rows + ranges) × (in_memory_ratio × 0.25 + (1 - in_memory_ratio) × 1.0)
		if isEquality {
			// ============================================================================
			// MySQL Implementation for ref access (sql_planner.cc:143-164 find_cost_for_ref)
			// ============================================================================
			// For secondary index ref access, MySQL uses:
			//   return min(table->file->page_read_cost(keyno, num_rows), worst_seeks)
			//
			// handler::page_read_cost(keyno, reads) (handler.cc:6083-6084):
			//   return table->cost_model()->page_read_cost(reads);
			//
			// Cost_model_table::page_read_cost(pages) (opt_costmodel.cc:79-92):
			//   in_mem = table->file->table_in_memory_estimate()
			//   pages_in_mem = pages * in_mem
			//   pages_on_disk = pages - pages_in_mem
			//   cost = pages_in_mem * 0.25 + pages_on_disk * 1.0
			//
			// ============================================================================
			// This Implementation
			// ============================================================================
			// MySQL formula for ref access: page_read_cost(num_rows)
			rowLookupCost = pageReadCost(ctx, float64(estimatedRows), dataFileLength, bufferPoolSize)
			cost.AccessMethod = AccessMethodIndexRef
			// MySQL 有 worst_seeks 限制，防止成本过高
			// 这是一个人为的成本上限，用于弥补 MySQL 没有正确估计 ref 访问的缓存效果——当进行多次 ref 访问时，
			// 后续访问会命中缓存，而不是每次都独立seek。
			tableScanCost := estimateTableScanCost80(ctx, tableInfo, 1.0, tableInfo.GetTableRows())
			worstSeeks := tableScanCost.IOCost // 使用全表扫描的 IO 成本作为上限
			if rowLookupCost > worstSeeks {
				rowLookupCost = worstSeeks
			}
			cost.Details = fmt.Sprintf("Index ref lookup (MySQL 8.0) on %s: %d rows, lookup=%.2f",
				index.Name, estimatedRows, rowLookupCost)
		} else {
			// ============================================================================
			// MySQL Implementation for range scan (handler.cc:6064-6080)
			// ============================================================================
			// handler::read_cost(index, ranges, rows):
			//   io_cost = read_time(index, ranges, rows) * page_read_cost(1.0)
			//
			// handler::read_time(index, ranges, rows) (handler.h:4984-4987):
			//   return ranges + rows;  // for secondary index
			//
			// page_read_cost(1.0) (opt_costmodel.cc:79-92):
			//   in_mem = table->file->table_in_memory_estimate()
			//   cost = in_mem * 0.25 + (1-in_mem) * 1.0
			//
			// ============================================================================
			// This Implementation
			// ============================================================================
			// MySQL formula: read_time = ranges + rows
			// ranges 来自 IN 条件展开（numRanges），模拟 MySQL Index Dive 行为
			ranges := float64(numRanges)
			readTime := ranges + float64(estimatedRows)

			// page_read_cost(1.0) considers memory vs disk ratio
			singlePageCost := pageReadCost(ctx, 1.0, dataFileLength, bufferPoolSize)
			rowLookupCost = readTime * singlePageCost

			cost.Details = fmt.Sprintf("Index range scan (MySQL 8.0) on %s: %d rows, read_time=%.1f, page_cost=%.4f, lookup=%.2f",
				index.Name, estimatedRows, readTime, singlePageCost, rowLookupCost)
		}

		cost.IOCost = indexTreeTraversalCost + rowLookupCost
		cost.CPUCost = float64(estimatedRows) * ctx.Cost.RowEvaluateCost
		cost.TotalCost = cost.IOCost + cost.CPUCost
	}

	cost.Filtered = indexSelectivity * 100.0
	cost.RowsExaminedPerScan = estimatedRows
	cost.RowsProducedPerJoin = estimatedRows

	return cost
}

// estimateIndexScanCost80 calculates cost for full index scan (MySQL 8.0)
// This corresponds to EXPLAIN access_type = "index", which reads the entire index.
//
// Index Full Scan is typically used when:
// - ORDER BY can use the index order to avoid sorting
// - Covering index: all needed columns are in the index
// - Need to scan most of the data, but index is smaller than table
//
// Parameters:
//   - index: the index to scan
//   - tableInfo: table statistics
//   - selectivity: fraction of rows that pass the WHERE filter (after scanning)
//   - estimatedRows: rows after applying WHERE filter
//   - isCovering: true if this is a covering index (no table access needed)
//
// MySQL Implementation Reference (handler.cc):
//   - read_cost = handler::read_cost(index, ranges=1, total_rows)
//   - For full index scan: read_time = 1 + total_rows (handler.h:4984-4987)
//   - io_cost = read_time * page_read_cost(1.0)
//   - cpu_cost = total_rows * row_evaluate_cost
func estimateIndexScanCost80(ctx *CostContext, index *db.VirtualIndex, tableInfo *db.TableInfo,
	selectivity float64, estimatedRows int64, isCovering bool) *QueryCost {

	tableRows := tableInfo.GetTableRows()

	cost := &QueryCost{
		AccessMethod:  AccessMethodIndexScan,
		IndexUsed:     index.Name,
		indexesUsed:   []string{index.Name},
		EstimatedRows: tableRows, // Full index scan reads all rows
		JoinCosts:     make([]JoinCost, 0),
	}

	// Get buffer pool size and data file length for memory estimation
	bufferPoolSize := tableInfo.GetStats().GetBufferPoolSize()
	if bufferPoolSize <= 0 {
		bufferPoolSize = defaultMemoryBufferSize80
	}

	// Get index statistics
	indexStats := index.GetStatistics()
	var indexPages int64
	if indexStats != nil && indexStats.LeafPages > 0 {
		indexPages = indexStats.LeafPages
	} else if indexStats != nil && indexStats.IndexPages > 0 {
		indexPages = indexStats.IndexPages
	} else {
		// Estimate index pages: index is typically smaller than table data
		// Rough estimate: index size ≈ data size / 4 (assumes ~25% of data size)
		indexPages = tableInfo.GetTotalPages() / 4
		if indexPages < 1 {
			indexPages = 1
		}
	}

	// Calculate index size for memory estimation
	pageSize := tableInfo.GetPageConfig().GetPageSize()
	indexSize := indexPages * pageSize

	// I/O cost for reading index pages
	indexReadCost := pageReadCost(ctx, float64(indexPages), indexSize, bufferPoolSize)

	var totalIOCost float64
	var details string

	if isCovering {
		// Covering index: no need to access the table, only read index
		totalIOCost = indexReadCost
		details = fmt.Sprintf("Index full scan (covering) on %s: %d index pages, %d rows",
			index.Name, indexPages, tableRows)
	} else {
		// Non-covering index: need to access table for each row (random I/O)
		// Table access cost is similar to range scan's row lookup
		dataFileLength := tableInfo.GetDataLength()

		// Row lookup cost: each row requires random I/O to fetch from table
		// For full index scan, we assume poor locality (random access pattern)
		rowLookupCost := pageReadCost(ctx, float64(estimatedRows), dataFileLength, bufferPoolSize)

		totalIOCost = indexReadCost + rowLookupCost
		details = fmt.Sprintf("Index full scan on %s: %d index pages, %d rows, index_io=%.2f, table_io=%.2f",
			index.Name, indexPages, tableRows, indexReadCost, rowLookupCost)
	}

	// CPU cost: evaluate each row
	cpuCost := float64(tableRows) * ctx.Cost.RowEvaluateCost

	cost.IOCost = totalIOCost
	cost.CPUCost = cpuCost
	cost.TotalCost = totalIOCost + cpuCost
	cost.Details = details

	cost.Filtered = selectivity * 100.0
	cost.RowsExaminedPerScan = tableRows
	cost.RowsProducedPerJoin = estimatedRows // Rows after WHERE filter

	return cost
}

// estimateTableScanCost80 calculates cost for full table scan (MySQL 8.0)
// Referring to MySQL source code (sql/opt_costconstants.h):
// - read_cost = pages * io_block_read_cost (or memory_block_read_cost)
// - eval_cost = rows * ROW_EVALUATE_COST
// - total_cost = read_cost + eval_cost
//
// Note on EstimatedRows semantics:
// For full table scan, MySQL EXPLAIN shows total rows to scan (not filtered rows).
// We set EstimatedRows = tableRows to match MySQL EXPLAIN behavior.
// The filtered row count is preserved in RowsProducedPerJoin.
func estimateTableScanCost80(ctx *CostContext, tableInfo *db.TableInfo,
	selectivity float64, filteredRows int64) *QueryCost {
	tableRows := tableInfo.GetTableRows()

	cost := &QueryCost{
		AccessMethod:  AccessMethodTableScan,
		EstimatedRows: tableRows, // Match MySQL EXPLAIN: rows to scan
	}

	// MySQL 8.0 read_cost for table scan (from sql/opt_costconstants.h):
	// - MEMORY_BLOCK_READ_COST = 0.25 (data in buffer pool)
	// - IO_BLOCK_READ_COST = 1.0 (data on disk)
	// We use MemoryBlockReadCost80 assuming data is mostly in buffer pool.
	bufferPoolSize := tableInfo.GetStats().GetBufferPoolSize()
	readCost := pageReadCost(ctx, float64(tableInfo.GetTotalPages()), tableInfo.GetDataLength(), bufferPoolSize)

	// eval_cost: CPU cost to evaluate all scanned rows
	// MySQL uses ROW_EVALUATE_COST = 0.1 per row
	evalCost := float64(tableRows) * ctx.Cost.RowEvaluateCost

	cost.IOCost = readCost
	cost.CPUCost = evalCost
	cost.TotalCost = readCost + evalCost

	cost.Details = fmt.Sprintf("Full table scan (MySQL 8.0): %d pages, %d rows examined, %d rows after filter (%.2f%% selectivity)",
		tableInfo.GetTotalPages(), tableRows, filteredRows, selectivity*100)

	cost.Filtered = selectivity * 100.0
	cost.RowsExaminedPerScan = tableRows
	cost.RowsProducedPerJoin = filteredRows // Rows after WHERE filter

	return cost
}

// recalculateIndexCost recalculates index cost with new selectivity
func recalculateIndexCost(ctx *CostContext, result *ExprCostResult, tableInfo *db.TableInfo,
	newSelectivity float64, newEstimatedRows int64) *QueryCost {
	if result == nil || len(result.Indexes) == 0 {
		return nil
	}

	if result.IsIndexMerge {
		return estimateIndexMergeUnionCost(ctx, result.Indexes, tableInfo, newSelectivity, newEstimatedRows)
	}

	// Use the IsEquality from the first index candidate
	isEquality := result.Indexes[0].IsEquality
	return estimateSingleIndexCost80(ctx, result.Indexes[0].Index, tableInfo, newSelectivity, newEstimatedRows, isEquality)
}

// ==============================================================================
// Sort and Group Cost
// ==============================================================================

// estimateSortCost80 calculates sort cost (MySQL 8.0)
// Uses merge-sort algorithm cost model with consideration for sort buffer limits.
func estimateSortCost80(ctx *CostContext, rows int64, sortBufferRows int64) float64 {
	if rows == 0 {
		return 0
	}

	// CPU cost: O(n log n) comparisons for merge sort
	comparisons := float64(rows) * math.Log2(float64(rows))
	cpuCost := comparisons * ctx.Cost.KeyCompareCost

	ioCost := 0.0
	if rows > sortBufferRows {
		// External sort I/O cost:
		// - Factor 2.0: each row is written once to temp file and read back once
		// - Divisor 100.0: rows are grouped into blocks (~100 rows per I/O block)
		// This models the overhead of spilling to disk and merging sorted runs.
		ioCost = float64(rows) * 2.0 * ctx.Cost.IOBlockReadCost / 100.0
	}

	return cpuCost + ioCost
}

// estimateGroupedRows estimates the number of rows after GROUP BY
// by looking up NDV (number of distinct values) of group columns.
// After grouping, the row count is reduced to the number of distinct groups.
func estimateGroupedRows(table *explain.VirtualTable, tinfo *db.TableInfo, estimatedRows int64) int64 {
	if table.GroupFields.Len() == 0 || estimatedRows <= 1 {
		return estimatedRows
	}

	groupedRows := int64(1)
	hasNDV := false

	for _, gf := range table.GroupFields.All() {
		colName := gf.Name()
		if colName == "" {
			// Expression in GROUP BY (e.g., GROUP BY YEAR(date)), can't estimate NDV
			continue
		}

		colStats := tinfo.GetColumnStats(colName)
		if colStats != nil && colStats.GetDistinctCount() > 1 {
			if !hasNDV {
				groupedRows = colStats.GetDistinctCount()
			} else {
				groupedRows *= colStats.GetDistinctCount()
			}
			hasNDV = true
		}
	}

	if !hasNDV {
		// No cardinality info available, use sqrt heuristic
		groupedRows = int64(math.Sqrt(float64(estimatedRows)))
		if groupedRows < 1 {
			groupedRows = 1
		}
	}

	// Cap at estimatedRows (can't have more groups than rows)
	if groupedRows > estimatedRows {
		groupedRows = estimatedRows
	}

	return groupedRows
}

// estimateGroupCost80 calculates group cost (MySQL 8.0)
func estimateGroupCost80(ctx *CostContext, rows int64, sortBufferRows int64) float64 {
	if rows == 0 {
		return 0
	}

	hashCost := float64(rows) * ctx.Cost.RowEvaluateCost
	sortCost := estimateSortCost80(ctx, rows, sortBufferRows)

	if hashCost < sortCost {
		return hashCost
	}
	return sortCost
}

type CostContext struct {
	DB   *db.DBContext
	Cost *costModel
}

// costModel 存储 MySQL 成本常量
// 优先从 mysql.server_cost 和 mysql.engine_cost 表动态获取
// 如果获取失败，则使用 constants.go 中的默认值
type costModel struct {
	// Storage Engine Cost Constants (mysql.engine_cost)
	MemoryBlockReadCost float64 // memory_block_read_cost
	IOBlockReadCost     float64 // io_block_read_cost

	// Server Cost Constants (mysql.server_cost)
	RowEvaluateCost           float64 // row_evaluate_cost
	KeyCompareCost            float64 // key_compare_cost
	DiskTempTableCreateCost   float64 // disk_temptable_create_cost
	DiskTempTableRowCost      float64 // disk_temptable_row_cost
	MemoryTempTableCreateCost float64 // memory_temptable_create_cost
	MemoryTempTableRowCost    float64 // memory_temptable_row_cost
}

// serverCostRow 用于映射 mysql.server_cost 表的查询结果
type serverCostRow struct {
	CostName     string   `gorm:"column:cost_name"`
	CostValue    *float64 `gorm:"column:cost_value"`
	DefaultValue float64  `gorm:"column:default_value"`
}

// engineCostRow 用于映射 mysql.engine_cost 表的查询结果
type engineCostRow struct {
	EngineName   string   `gorm:"column:engine_name"`
	CostName     string   `gorm:"column:cost_name"`
	CostValue    *float64 `gorm:"column:cost_value"`
	DefaultValue float64  `gorm:"column:default_value"`
}

// newCostModel 创建一个使用默认值的 costModel
// 根据 MySQL 版本选择不同的默认值：
//   - MySQL 8.0+: 使用 8.0 的成本常量
//   - MySQL 5.7: 使用 5.7 的成本常量
//   - 其他/未知: 使用 8.0 的成本常量作为默认
func newCostModel(version *util.MySQLVersion) *costModel {
	cm := &costModel{
		// Storage Engine Cost Constants (5.7 和 8.0 相同)

		// 从内存缓冲区读取数据块的成本
		// MySQL: memory_block_read_cost = 0.25
		MemoryBlockReadCost: 0.25,

		// 从磁盘读取数据块的成本
		// MySQL: io_block_read_cost = 1.0
		IOBlockReadCost: 1.0,

		// Memory Temp Table Cost (5.7 和 8.0 相同)

		// 创建内存临时表的成本
		MemoryTempTableCreateCost: 1,

		// 内存临时表每行的成本
		// MySQL: memory_temptable_row_cost = 0.1
		MemoryTempTableRowCost: 0.1,
	}

	// 根据版本选择不同的 Server Cost Constants
	if version != nil && version.IsValid() && version.IsMySQL() && !version.GEV8() {
		// MySQL 5.7

		// 评估每行条件的成本
		// MySQL 5.7: row_evaluate_cost = 0.2
		cm.RowEvaluateCost = 0.2

		// 比较键值的成本
		// MySQL 5.7: key_compare_cost = 0.1
		cm.KeyCompareCost = 0.1

		// 创建磁盘临时表的成本
		// MySQL 5.7: disk_temptable_create_cost = 40.0
		cm.DiskTempTableCreateCost = 40.0

		// 磁盘临时表每行的成本
		// MySQL 5.7: disk_temptable_row_cost = 1.0
		cm.DiskTempTableRowCost = 1.0
	} else {
		// MySQL 8.0+ 或 未知版本

		// 评估每行条件的成本
		// MySQL: row_evaluate_cost = 0.1
		cm.RowEvaluateCost = 0.1

		// 比较键值的成本
		// MySQL: key_compare_cost = 0.05
		cm.KeyCompareCost = 0.05

		// 创建磁盘临时表的成本
		// MySQL: disk_temptable_create_cost = 20.0
		cm.DiskTempTableCreateCost = 20

		// 磁盘临时表每行的成本
		// MySQL: disk_temptable_row_cost = 0.5
		cm.DiskTempTableRowCost = 0.5
	}

	return cm
}

// NewCostContext 创建 CostContext
// 优先从 MySQL 动态获取成本常量，如果获取失败则使用默认值
// 注意：mysql.server_cost 和 mysql.engine_cost 表仅在 MySQL 5.7+ 中存在
// MariaDB 使用不同的成本模型配置方式，暂时使用默认值
func NewCostContext(dbCtx *db.DBContext) *CostContext {
	var version *util.MySQLVersion
	if dbCtx != nil {
		version = &dbCtx.Version
	}

	cm := newCostModel(version)

	if dbCtx == nil || !dbCtx.ValidDB() {
		return &CostContext{
			DB:   dbCtx,
			Cost: cm,
		}
	}

	// 检查 MySQL 版本，mysql.server_cost 和 mysql.engine_cost 仅在 MySQL 5.7+ 存在
	// MariaDB 使用不同的成本模型，暂时使用默认值
	if version == nil || !version.IsValid() || version.IsMariaDB() {
		return &CostContext{
			DB:   dbCtx,
			Cost: cm,
		}
	}

	// MySQL 5.6 及更早版本没有这些系统表
	if version.Major < 5 || (version.Major == 5 && version.Minor < 7) {
		return &CostContext{
			DB:   dbCtx,
			Cost: cm,
		}
	}

	gormDB := dbCtx.GetDB()

	// 从 mysql.server_cost 获取服务器成本常量
	var serverCosts []serverCostRow
	if err := gormDB.Raw("SELECT cost_name, cost_value, default_value FROM mysql.server_cost").Scan(&serverCosts).Error; err == nil {
		for _, row := range serverCosts {
			// 优先使用 cost_value，如果为 NULL 则使用 default_value
			value := row.DefaultValue
			if row.CostValue != nil {
				value = *row.CostValue
			}

			switch row.CostName {
			case "row_evaluate_cost":
				cm.RowEvaluateCost = value
			case "key_compare_cost":
				cm.KeyCompareCost = value
			case "disk_temptable_create_cost":
				cm.DiskTempTableCreateCost = value
			case "disk_temptable_row_cost":
				cm.DiskTempTableRowCost = value
			case "memory_temptable_create_cost":
				cm.MemoryTempTableCreateCost = value
			case "memory_temptable_row_cost":
				cm.MemoryTempTableRowCost = value
			}
		}
	}

	// 从 mysql.engine_cost 获取存储引擎成本常量
	// 优先使用 InnoDB 的配置，如果没有则使用 default 引擎的配置
	var engineCosts []engineCostRow
	if err := gormDB.Raw("SELECT engine_name, cost_name, cost_value, default_value FROM mysql.engine_cost WHERE engine_name IN ('default', 'InnoDB') ORDER BY engine_name DESC").Scan(&engineCosts).Error; err == nil {
		// 先处理 default，再处理 InnoDB（InnoDB 会覆盖 default）
		for _, row := range engineCosts {
			value := row.DefaultValue
			if row.CostValue != nil {
				value = *row.CostValue
			}

			switch row.CostName {
			case "memory_block_read_cost":
				cm.MemoryBlockReadCost = value
			case "io_block_read_cost":
				cm.IOBlockReadCost = value
			}
		}
	}

	return &CostContext{
		DB:   dbCtx,
		Cost: cm,
	}
}

// isCoveringIndex 检查索引是否覆盖了查询的字段
// table是物理表
func isCoveringIndex(table *explain.VirtualTable, index *db.VirtualIndex) bool {
	// @TODO
	// SELECT city, COUNT(*) as cnt FROM cost_test_users GROUP BY city ORDER BY city
	// 这种情况，由于COUNT(*)的*被展开了，则导致返回false
	selectFields := table.SelectFields
	for _, field := range selectFields.All() {
		if field.Column != nil {
			table := field.Column.GetTableNameL()
			colName := field.Column.GetColumnNameL()
			if (table != "" && index.TableL != table) ||
				!index.ContainsColumn(colName) {
				return false
			}
		} else if len(field.Columns) > 0 {
			for _, col := range field.Columns {
				table := col.GetTableNameL()
				if (table != "" && index.TableL != table) ||
					!index.ContainsColumn(col.GetColumnNameL()) {
					return false
				}
			}
		}
	}
	return true
}
