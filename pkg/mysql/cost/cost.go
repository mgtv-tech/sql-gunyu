package cost

import (
	"fmt"
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

type TableInfoMap struct {
	TableInfos map[relation.Key]*db.TableInfo
}

func (tim *TableInfoMap) Len() int {
	if tim == nil {
		return 0
	}
	return len(tim.TableInfos)
}

func (tim *TableInfoMap) GetTableStat(key relation.Key) *db.TableStats {
	if info := tim.GetTableInfo(key); info != nil {
		return info.GetStats()
	}
	return nil
}

func (tim *TableInfoMap) GetTableInfo(key relation.Key) *db.TableInfo {
	if tim == nil {
		return nil
	}
	return tim.TableInfos[key]
}

// GetTableInfoFor resolves a physical virtual table by its canonical relation
// identity. The bare-name fallback exists only for unresolved legacy callers
// and succeeds when that table name is globally unique in the request.
func (tim *TableInfoMap) GetTableInfoFor(table *explain.VirtualTable) *db.TableInfo {
	if tim == nil || table == nil {
		return nil
	}
	key := physicalRelationKey(table)
	if info := tim.TableInfos[key]; info != nil {
		return info
	}
	if key.Database != "" {
		return nil
	}
	return uniqueTableInfoByName(tim.TableInfos, key.Table, table.GetRealNameO(), table.GetRealNameL())
}

// GetTableInfoByName is a compatibility lookup for callers that do not have a
// relation key. It returns nil when the bare name identifies more than one
// database relation.
func (tim *TableInfoMap) GetTableInfoByName(tableNames ...string) *db.TableInfo {
	if tim == nil {
		return nil
	}
	return uniqueTableInfoByName(tim.TableInfos, tableNames...)
}

func uniqueTableInfoByName(tableInfos map[relation.Key]*db.TableInfo, names ...string) *db.TableInfo {
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			wanted[strings.ToLower(name)] = true
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	var match *db.TableInfo
	matches := 0
	for key, info := range tableInfos {
		if info == nil || !wanted[strings.ToLower(key.Table)] {
			continue
		}
		matches++
		match = info
		if matches > 1 {
			return nil
		}
	}
	return match
}

// IndexCandidate represents an index that can be used for a condition branch
type IndexCandidate struct {
	Index       *db.VirtualIndex
	Selectivity float64
	Condition   parser.ExprNode
	IsEquality  bool // true for equality lookups (=, IN), false for range scans (>, <, BETWEEN)
	IsCovering  bool
	// ROREligible means the scan produces row identifiers in an order that can
	// participate in an Index Merge intersection. Equality scans are eligible;
	// range scans are eligible only on the clustered primary key.
	ROREligible bool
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

// getSortBufferSize 获取 sort_buffer_size 配置值（字节数）
func getSortBufferSize(ctx *db.DBContext) int64 {
	if ctx == nil || !ctx.HasOnlineSession() {
		return defaultSortBufferSize80
	}
	if size, ok := ctx.SessionSortBufferSize(); ok && size > 0 {
		return size
	}
	return defaultSortBufferSize80
}

// sortRowSizeBytes returns the estimated byte width of a row in sort buffers,
// preferring observed table average row length over the default fallback.
func sortRowSizeBytes(info *db.TableInfo) int64 {
	if info != nil {
		if info.Meta != nil && info.Meta.AvgRowLength > 0 {
			return info.Meta.AvgRowLength
		}
		if info.PageConfig != nil && info.PageConfig.AvgRowLength > 0 {
			return info.PageConfig.AvgRowLength
		}
	}
	return estimatedSortRowSize80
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
	table *explain.VirtualTable, tableInfo *db.TableInfo) *QueryCost {
	if len(indexes) == 0 || whereDNF == nil {
		return nil
	}

	// An overflowed DNF is incomplete and must not be fed into an alternative
	// estimator with different semantics. The access-path enumerator keeps only
	// conservative scan candidates and attaches an explicit warning.
	if whereDNF.Overflow {
		return nil
	}

	// 对每个 Conjunct（AND 组）整体匹配索引
	conjunctResults := make([]*ConjunctCostResult, 0, len(whereDNF.Conjuncts))
	for _, conj := range whereDNF.Conjuncts {
		result := evaluateConjunctIndexAccess(ctx, conj, indexes, table, tableInfo)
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
		} else if !result.IsIndexMerge && result.BestIndex != nil {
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
	if allCanUseIndex && len(allCandidates) == len(conjunctResults) && len(allCandidates) >= 2 && hasDifferentIndexes(allCandidates) {
		mergeType := determineIndexMergeType(allCandidates)
		var mergeCost *QueryCost
		if indexMergeSwitchEnabled(tableInfo, mergeType) {
			mergeCost = estimateIndexMergeUnionCost(ctx, allCandidates, tableInfo,
				combinedSelectivity, estimatedRows)
		}

		if mergeType == "sort_union" && mergeCost != nil {
			sortBufferSize := getSortBufferSize(ctx.DB)
			sortBufferRows := calcSortBufferRows(sortBufferSize, sortRowSizeBytes(tableInfo))
			sortCost := estimateSortCost80(ctx, estimatedRows, sortBufferRows)
			mergeCost.TotalCost += sortCost
			mergeCost.CPUCost += sortCost
		}

		if mergeCost != nil {
			return mergeCost
		}
	}

	if allCanUseIndex && indexMergeSwitchEnabled(tableInfo, "union") {
		hasIntersectionBranch := false
		for _, result := range conjunctResults {
			hasIntersectionBranch = hasIntersectionBranch || result.IsIndexMerge
		}
		if hasIntersectionBranch {
			if mergeCost := estimateIndexMergeUnionOfIntersections(ctx, conjunctResults, tableInfo,
				combinedSelectivity, estimatedRows); mergeCost != nil {
				return mergeCost
			}
		}
	}

	// 所有 OR 分支使用同一索引：单索引多范围扫描
	// 不需要 Index Merge，直接作为同一索引上的多范围 range scan 估算成本
	if allCanUseIndex && len(allCandidates) == len(conjunctResults) && len(allCandidates) >= 1 && !hasDifferentIndexes(allCandidates) {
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
			covering := true
			for _, candidate := range allCandidates {
				covering = covering && candidate.IsCovering
			}
			cost := estimateSingleIndexCost80(ctx, idx, tableInfo,
				combinedIndexSelectivity, indexRows, isEquality, covering, len(allCandidates))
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
	indexSelectivity float64, estimatedRows int64, isEquality, isCovering bool, inRanges ...int) *QueryCost {
	options := indexAccessCostOptions{RowsAfterICP: estimatedRows, ClusterFactor: 0.75}
	if stats := index.GetStatistics(); stats != nil && stats.ClusterFactorValid {
		options.ClusterFactor = stats.ClusterFactor
	}
	return estimateSingleIndexCost80WithOptions(ctx, index, tableInfo, indexSelectivity,
		estimatedRows, isEquality, isCovering, options, inRanges...)
}

type indexAccessCostOptions struct {
	RowsAfterICP   int64
	ICPSelectivity float64
	UseICP         bool
	ClusterFactor  float64
}

func estimateSingleIndexCost80WithOptions(ctx *CostContext, index *db.VirtualIndex, tableInfo *db.TableInfo,
	indexSelectivity float64, estimatedRows int64, isEquality, isCovering bool,
	options indexAccessCostOptions, inRanges ...int) *QueryCost {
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

		var rowLookupCost float64

		// Get data file length for memory estimation
		dataFileLength := tableInfo.GetDataLength()
		if dataFileLength <= 0 {
			dataFileLength = tableInfo.GetTotalPages() * tableInfo.GetPageConfig().GetPageSize()
			if dataFileLength <= 0 {
				dataFileLength = tableInfo.GetPageConfig().GetPageSize()
			}
		}

		bufferPoolSize := tableInfo.GetBufferPoolSize()

		//  MySQL 二级索引回表成本计算 ： (rows + ranges) × page_read_cost(1.0)
		// (rows + ranges) × (in_memory_ratio × 0.25 + (1 - in_memory_ratio) × 1.0)
		lookupRows := estimatedRows
		if options.UseICP && options.RowsAfterICP > 0 && options.RowsAfterICP < lookupRows {
			lookupRows = options.RowsAfterICP
		}
		lookupPages := secondaryLookupPages(tableInfo, lookupRows, options.ClusterFactor)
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
			if isCovering {
				rowLookupCost = indexOnlyReadCost80(ctx, index, estimatedRows)
				if ctx.wholeQueryCost {
					rowLookupCost = workIndexReadCost(ctx, index, tableInfo, estimatedRows)
				}
			} else {
				rowLookupCost = pageReadCost(ctx, lookupPages, dataFileLength, bufferPoolSize)
			}
			cost.AccessMethod = AccessMethodIndexRef
			// MySQL 有 worst_seeks 限制，防止成本过高
			// 这是一个人为的成本上限，用于弥补 MySQL 没有正确估计 ref 访问的缓存效果——当进行多次 ref 访问时，
			// 后续访问会命中缓存，而不是每次都独立seek。
			tableScanCost := estimateTableScanCost80(ctx, tableInfo, 1.0, tableInfo.GetTableRows())
			worstSeeks := tableScanCost.IOCost // 使用全表扫描的 IO 成本作为上限
			if !isCovering && rowLookupCost > worstSeeks {
				rowLookupCost = worstSeeks
			}
			cost.Details = fmt.Sprintf("Index ref lookup (MySQL 8.0) on %s: %d index rows, %d table rows, %.1f pages, lookup=%.2f",
				index.Name, estimatedRows, lookupRows, lookupPages, rowLookupCost)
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
			if isCovering {
				if ctx.wholeQueryCost {
					// In whole-query work mode, covering range scans read index leaf
					// pages across numRanges intervals; CPUCost below accounts for
					// evaluating estimatedRows once without double-charging.
					rowLookupCost = workRangeIndexReadCost(ctx, index, tableInfo, estimatedRows, numRanges)
				} else {
					// Covering range read_cost includes walking index blocks and
					// processing each range key; prefix_cost then adds row
					// evaluation separately.
					rowLookupCost = indexOnlyReadCost80(ctx, index, estimatedRows) +
						float64(estimatedRows)*ctx.Cost.RowEvaluateCost
				}
			} else if ctx.wholeQueryCost && !index.IsPrimary {
				// In whole-query work mode, a non-covering secondary index range
				// scans secondary leaf pages across numRanges intervals and then
				// performs one clustered-index lookup per surviving (post-ICP)
				// row, plus disk I/O premium for distinct uncached table pages.
				indexReadCost := workRangeIndexReadCost(ctx, index, tableInfo, estimatedRows, numRanges)
				rowLookupCost = indexReadCost + workSecondaryLookupCost(ctx, lookupRows, lookupPages, dataFileLength, bufferPoolSize)
			} else {
				indexReadCost := float64(numRanges)*singlePageCost +
					float64(estimatedRows)*ctx.Cost.RowEvaluateCost
				rowLookupCost = indexReadCost + pageReadCost(ctx, lookupPages, dataFileLength, bufferPoolSize)
			}

			cost.Details = fmt.Sprintf("Index range scan (MySQL 8.0) on %s: %d index rows, %d table rows, %.1f pages, read_time=%.1f, page_cost=%.4f, lookup=%.2f",
				index.Name, estimatedRows, lookupRows, lookupPages, readTime, singlePageCost, rowLookupCost)
		}

		cost.IOCost = rowLookupCost
		cost.CPUCost = float64(estimatedRows) * ctx.Cost.RowEvaluateCost
		cost.TotalCost = cost.IOCost + cost.CPUCost
	}

	cost.Filtered = indexSelectivity * 100.0
	cost.RowsExaminedPerScan = estimatedRows
	cost.RowsProducedPerJoin = estimatedRows
	if options.UseICP {
		cost.Details += fmt.Sprintf(", ICP selectivity=%.4f rows_after_icp=%d cluster_factor=%.3f",
			options.ICPSelectivity, options.RowsAfterICP, options.ClusterFactor)
	}

	return cost
}

func secondaryLookupPages(tableInfo *db.TableInfo, rows int64, clusterFactor float64) float64 {
	if rows <= 0 {
		return 0
	}
	rowsPerPage := float64(1)
	if tableInfo != nil && tableInfo.GetRowsPerPage() > 0 {
		rowsPerPage = tableInfo.GetRowsPerPage()
	}
	sequentialPages := math.Ceil(float64(rows) / rowsPerPage)
	randomPages := float64(rows)
	clusterFactor = math.Max(0, math.Min(clusterFactor, 1))
	pages := sequentialPages + (randomPages-sequentialPages)*clusterFactor
	if tableInfo != nil && tableInfo.GetTotalPages() > 0 {
		pages = math.Min(pages, float64(tableInfo.GetTotalPages()))
	}
	return math.Max(pages, 1)
}

// indexOnlyReadCost80 mirrors handler::index_only_read_time(). MySQL assumes
// half-full key blocks and charges (records + keys_per_block - 1) divided by
// keys_per_block; the non-integral formula is visible in EXPLAIN read_cost.
func indexOnlyReadCost80(ctx *CostContext, index *db.VirtualIndex, rows int64) float64 {
	return indexOnlyReadBlocks80(index, float64(rows)) * ctx.Cost.IOBlockReadCost
}

func indexOnlyReadBlocks80(index *db.VirtualIndex, rows float64) float64 {
	if rows <= 0 {
		return 0
	}
	keyLength := int64(0)
	if index != nil && index.Statistics != nil {
		keyLength = index.Statistics.KeyLength
	}
	if keyLength <= 0 {
		keyLength = 64
	}
	const blockSize = int64(16 * 1024)
	const rowIDLength = int64(8)
	keysPerBlock := blockSize/2/(min(keyLength, blockSize)+rowIDLength) + 1
	if keysPerBlock < 1 {
		keysPerBlock = 1
	}
	return 1 + (rows-1)/float64(keysPerBlock)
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
	}

	// Get buffer pool size and data file length for memory estimation
	bufferPoolSize := tableInfo.GetBufferPoolSize()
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
	bufferPoolSize := tableInfo.GetBufferPoolSize()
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
	return estimateSingleIndexCost80(ctx, result.Indexes[0].Index, tableInfo,
		newSelectivity, newEstimatedRows, isEquality, result.Indexes[0].IsCovering)
}

// ==============================================================================
// Sort and Group Cost
// ==============================================================================

// estimateSortCost80 calculates classic-optimizer filesort cost. MySQL adds
// prefix_rowcount, not an n*log(n) runtime estimate, to EXPLAIN query_cost.
func estimateSortCost80(ctx *CostContext, rows int64, sortBufferRows int64) float64 {
	if rows <= 0 {
		return 0
	}
	return float64(rows)
}

// estimateSortCostForOptions prices filesort work consistently with the active
// cost mode. Classic EXPLAIN calibration keeps estimateSortCost80(rows); whole-
// query recommendation work models O(N log N) comparisons, row movement, and
// external merge-sort I/O when input bytes exceed sort_buffer_size.
func estimateSortCostForOptions(ctx *CostContext, rows int64, rowSizeBytes int64, options OptimizeOptions) float64 {
	if rows <= 0 {
		return 0
	}
	if rowSizeBytes <= 0 {
		rowSizeBytes = estimatedSortRowSize80
	}
	sortBufferSize := getSortBufferSize(ctx.DB)
	sortBufferRows := calcSortBufferRows(sortBufferSize, rowSizeBytes)
	if !options.WholeQueryCost {
		return estimateSortCost80(ctx, rows, sortBufferRows)
	}
	model := ctx.Cost
	if rows == 1 {
		return model.RowEvaluateCost
	}
	n := float64(rows)
	cpuCost := n * (math.Log2(n)*model.KeyCompareCost + model.RowEvaluateCost)
	if rows <= sortBufferRows {
		return cpuCost
	}
	runs := math.Ceil(n / float64(sortBufferRows))
	pageBytes := float64(db.DefaultPageSize)
	runPages := math.Max(1, math.Ceil(n*float64(rowSizeBytes)/pageBytes))
	mergeFanIn := math.Max(2, float64(sortBufferSize)/pageBytes)
	mergePasses := math.Max(1, math.Ceil(math.Log(runs)/math.Log(mergeFanIn)))
	spillCost := runPages * 2.0 * mergePasses * model.IOBlockReadCost
	return cpuCost + spillCost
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

type CostContext struct {
	wholeQueryCost bool
	DB             *db.DBContext
	Cost           *costModel
	sampleCache    *db.SampleMatchCache
}

func (c *CostContext) sampleMatchCache() *db.SampleMatchCache {
	if c == nil {
		return nil
	}
	if c.sampleCache != nil {
		return c.sampleCache
	}
	if c.DB != nil {
		return c.DB.SampleMatchCache()
	}
	return nil
}

// costModel 存储 MySQL 成本常量
// 优先从 mysql.server_cost 和 mysql.engine_cost 表动态获取
// 如果获取失败，则使用 constants.go 中的默认值
type costModel struct {
	// Storage Engine Cost Constants (mysql.engine_cost)
	MemoryBlockReadCost float64 // memory_block_read_cost
	IOBlockReadCost     float64 // io_block_read_cost

	// Profile names the internal constant set. Empty keeps the historical
	// unlabeled model. MySQL 5.6 sets InternalCostProfileMySQL56.
	Profile string

	// Server Cost Constants (mysql.server_cost)
	RowEvaluateCost           float64 // row_evaluate_cost
	KeyCompareCost            float64 // key_compare_cost
	DiskTempTableCreateCost   float64 // disk_temptable_create_cost
	DiskTempTableRowCost      float64 // disk_temptable_row_cost
	MemoryTempTableCreateCost float64 // memory_temptable_create_cost
	MemoryTempTableRowCost    float64 // memory_temptable_row_cost
}

// InternalCostProfileMySQL56 labels the internal constants used for MySQL 5.6.
// The numbers match the MySQL 5.7 constants because 5.6 has no mysql.server_cost
// table. This is not a native 5.6 cost and must not be compared with EXPLAIN
// query_cost, which MySQL 5.6 does not report.
const InternalCostProfileMySQL56 = "mysql-5.6-internal-5.7-constants"

// newCostModel 创建一个使用默认值的 costModel
// 根据 MySQL 版本选择不同的默认值：
//   - MySQL 8.0+: 使用 8.0 的成本常量
//   - MySQL 5.7 和 MySQL 5.6: 使用同一组 5.7 数值。5.6 没有 mysql.server_cost，
//     因此标成 InternalCostProfileMySQL56，不是 5.6 原生代价。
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
		// MySQL 5.6 and 5.7 share these numeric constants. MySQL 5.6 cannot
		// read mysql.server_cost, so the profile marks them as internal.

		// 评估每行条件的成本
		// MySQL 5.7 constants, also used as the MySQL 5.6 internal profile: row_evaluate_cost = 0.2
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
		if version.BeforeMySQL57() {
			cm.Profile = InternalCostProfileMySQL56
		}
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
	var sampleCache *db.SampleMatchCache
	if dbCtx != nil {
		sampleCache = dbCtx.SampleMatchCache()
	}

	if dbCtx == nil || !dbCtx.HasOnlineSession() {
		return &CostContext{
			DB:          dbCtx,
			Cost:        cm,
			sampleCache: sampleCache,
		}
	}

	overrides := dbCtx.SessionCostConstants()
	if overrides.HasRowEvaluateCost {
		cm.RowEvaluateCost = overrides.RowEvaluateCost
	}
	if overrides.HasKeyCompareCost {
		cm.KeyCompareCost = overrides.KeyCompareCost
	}
	if overrides.HasDiskTempTableCreateCost {
		cm.DiskTempTableCreateCost = overrides.DiskTempTableCreateCost
	}
	if overrides.HasDiskTempTableRowCost {
		cm.DiskTempTableRowCost = overrides.DiskTempTableRowCost
	}
	if overrides.HasMemoryTempTableCreateCost {
		cm.MemoryTempTableCreateCost = overrides.MemoryTempTableCreateCost
	}
	if overrides.HasMemoryTempTableRowCost {
		cm.MemoryTempTableRowCost = overrides.MemoryTempTableRowCost
	}
	if overrides.HasMemoryBlockReadCost {
		cm.MemoryBlockReadCost = overrides.MemoryBlockReadCost
	}
	if overrides.HasIOBlockReadCost {
		cm.IOBlockReadCost = overrides.IOBlockReadCost
	}

	return &CostContext{
		DB:          dbCtx,
		Cost:        cm,
		sampleCache: sampleCache,
	}
}

// isCoveringIndex requires every bound dependency, including residual filters
// and join keys, to be available without fetching the clustered row.
func isCoveringIndex(table *explain.VirtualTable, index *db.VirtualIndex, tableInfo *db.TableInfo) bool {
	return coveringIndexColumns(table, index, tableInfo, false)
}

func coveringIndexColumns(table *explain.VirtualTable, index *db.VirtualIndex, tableInfo *db.TableInfo, requireFullWidth bool) bool {
	if table == nil || index == nil {
		return false
	}
	allowedTables := map[string]bool{
		strings.ToLower(table.GetNameL()):     true,
		strings.ToLower(table.GetRealNameL()): true,
		strings.ToLower(index.TableL):         true,
	}
	coveredColumn := func(column string) bool {
		column = strings.ToLower(column)
		for i, indexColumn := range index.ColumnsL {
			if !strings.EqualFold(indexColumn, column) {
				continue
			}
			part := index.PartOrder(i)
			// Proven prefix key parts (SUB_PART), expression keys, and unordered
			// indexes (HASH/FULLTEXT/SPATIAL) cannot supply full column values
			// for an index-only covering scan.
			if part.Expression || part.Unordered || (part.WidthKnown && !part.FullWidth) {
				continue
			}
			if requireFullWidth && !tableInfo.IndexPartCoversValue(index, i) {
				continue
			}
			return true
		}
		meta := tableInfo.GetColumn(column)
		return meta != nil && meta.PrimaryKey && (!requireFullWidth || tableInfo.Meta != nil && strings.EqualFold(tableInfo.Meta.Engine, "InnoDB"))
	}
	if table.AllColumns != nil {
		for _, column := range table.AllColumns.Items() {
			if !coveredColumn(column) {
				return false
			}
		}
	}
	// @TODO
	// SELECT city, COUNT(*) as cnt FROM cost_test_users GROUP BY city ORDER BY city
	// 这种情况，由于COUNT(*)的*被展开了，则导致返回false
	selectFields := table.SelectFields
	for _, field := range selectFields.All() {
		if field.Column != nil {
			tableName := firstNonEmptyCostString(
				field.Column.GetResolvedPhysicalTableNameL(),
				field.Column.GetOriginalTableNameL(),
				field.Column.GetTableNameL(),
			)
			colName := field.Column.GetColumnNameL()
			if (tableName != "" && !allowedTables[tableName]) || !coveredColumn(colName) {
				return false
			}
		} else if len(field.Columns) > 0 {
			for _, col := range field.Columns {
				tableName := firstNonEmptyCostString(
					col.GetResolvedPhysicalTableNameL(),
					col.GetOriginalTableNameL(),
					col.GetTableNameL(),
				)
				if (tableName != "" && !allowedTables[tableName]) || !coveredColumn(col.GetColumnNameL()) {
					return false
				}
			}
		}
	}
	return true
}
