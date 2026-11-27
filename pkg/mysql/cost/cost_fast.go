package cost

import (
	"math"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

// 候选索引
type CandidateIndex struct {
	Columns []CandidateIndexColumn
}

type CandidateIndexColumn struct {
	NameL string
	Type  CandidateIndexColumnType
}

type CandidateIndexColumnType int

const (
	CandidateIndexColumnTypeEq CandidateIndexColumnType = iota
	CandidateIndexColumnTypeJoin
	CandidateIndexColumnTypeIn // IN 条件：MySQL 视为多个单点等值范围，不截断 key part 链
	CandidateIndexColumnTypeRange
	CandidateIndexColumnTypeSort
	CandidateIndexColumnTypeGroup
	// CandidateIndexColumnTypeSubqueryIn requires whole-query cardinality evidence.
	CandidateIndexColumnTypeSubqueryIn
)

// FastEstimateSelectivityForCandidate 使用前缀基数快速估算选择性。
// 由于要考虑的是SQL指纹，所以不走index dive，不需要实际值。
// 算法：
//  1. 遍历 CandidateIndex.Columns
//  2. Eq/Join 列: 乘以 1/NDV(col)；无统计信息时 fallback COND_FILTER_EQUALITY(0.1)
//  3. Range 列: 乘以 COND_FILTER_INEQUALITY(0.3333)，然后停止
//  4. Sort 列: 不影响选择性，停止
//  5. 结果 clamp 到 [0, 1.0]
func FastEstimateSelectivityForCandidate(ctx *CostContext, index *CandidateIndex, tableInfo *db.TableInfo) float64 {
	if index == nil || len(index.Columns) == 0 {
		return COND_FILTER_ALLPASS
	}

	selectivity := 1.0
	tableRows := int64(0)
	if tableInfo != nil {
		tableRows = tableInfo.GetTableRows()
	}

	for _, col := range index.Columns {
		switch col.Type {
		case CandidateIndexColumnTypeSubqueryIn:
			// Unknown membership cardinality is not a short literal list. Do not
			// claim selectivity or usable trailing keys in the local estimate.
			goto done
		case CandidateIndexColumnTypeEq, CandidateIndexColumnTypeJoin:
			ndv := int64(0)
			if tableInfo != nil {
				cs := tableInfo.GetColumnStats(col.NameL)
				if cs != nil {
					ndv = cs.GetDistinctCount()
				}
			}
			if ndv > 1 && tableRows > 0 {
				selectivity *= 1.0 / float64(ndv)
			} else {
				selectivity *= COND_FILTER_EQUALITY
			}

		case CandidateIndexColumnTypeIn:
			// IN 视为多个单点等值范围，选择性 ≈ defaultInListSize / NDV
			// 不截断 key part 链（与 Eq 一致），继续处理后续列
			ndv := int64(0)
			if tableInfo != nil {
				cs := tableInfo.GetColumnStats(col.NameL)
				if cs != nil {
					ndv = cs.GetDistinctCount()
				}
			}
			if ndv > 1 {
				sel := float64(defaultInListSize) / float64(ndv)
				if sel > IN_MAX_FILTER {
					sel = IN_MAX_FILTER
				}
				selectivity *= sel
			} else {
				selectivity *= COND_FILTER_EQUALITY
			}

		case CandidateIndexColumnTypeRange:
			selectivity *= COND_FILTER_INEQUALITY
			// 范围列之后无法继续利用索引
			goto done

		case CandidateIndexColumnTypeSort, CandidateIndexColumnTypeGroup:
			// 排序/分组列不影响选择性
			goto done
		}
	}

done:
	if selectivity < 0 {
		selectivity = 0
	}
	if selectivity > 1.0 {
		selectivity = 1.0
	}
	return selectivity
}

// FastEstimateForCandidate 快速粗略估算conjunct在这个候选索引下的成本，用来筛选候选索引。
// 不做 index dive，适合 SQL 指纹级别的快速比较。
// 算法：
//  1. 调用 FastEstimateSelectivityForCandidate 获取选择性
//  2. estimatedRows = max(tableRows * selectivity, 1)
//  3. 第一列是 Eq/Join → ref 访问；否则 → range 访问
//  4. I/O 成本：ref 用 pageReadCost(estimatedRows)；range 用 (1+estimatedRows)*pageReadCost(1)
//  5. CPU 成本：estimatedRows * RowEvaluateCost
//  6. 排序/分组成本：Range 列会截断有序性，Sort/Group 列只有在 Range 列之前才能利用索引避免排序
//  7. 返回 ioCost + cpuCost + sortCost
func FastEstimateForCandidate(ctx *CostContext, index *CandidateIndex, conjunct *explain.Conjunct,
	tableInfo *db.TableInfo, table *explain.VirtualTable, selectivity float64) float64 {
	if index == nil || len(index.Columns) == 0 || tableInfo == nil {
		return math.MaxFloat64
	}

	// 估算行数
	tableRows := tableInfo.GetTableRows()
	if tableRows <= 0 {
		tableRows = 1
	}
	estimatedRows := float64(tableRows) * selectivity
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	// 判断访问方式：第一列是 Eq/Join/In → ref；否则 → range
	isRef := index.Columns[0].Type == CandidateIndexColumnTypeEq ||
		index.Columns[0].Type == CandidateIndexColumnTypeJoin ||
		index.Columns[0].Type == CandidateIndexColumnTypeIn

	columns := make([]string, 0, len(index.Columns))
	for _, column := range index.Columns {
		if column.NameL != "" {
			columns = append(columns, column.NameL)
		}
	}
	var dbCtx *db.DBContext
	if ctx != nil {
		dbCtx = ctx.DB
	}
	virtualIndex, err := dbCtx.BuildAnalysisVirtualIndex(tableInfo, tableInfo.GetTableName(), columns, false)
	if err != nil || virtualIndex == nil {
		return math.MaxFloat64
	}
	covering := table != nil && isCoveringIndex(table, virtualIndex, tableInfo)
	pathCost := estimateSingleIndexCost80(ctx, virtualIndex, tableInfo, selectivity,
		int64(estimatedRows), isRef, covering)
	if pathCost == nil || pathCost.TotalCost <= 0 {
		return math.MaxFloat64
	}

	// 排序/分组成本
	// 索引能否为 ORDER BY / GROUP BY 提供有序性取决于：
	//   Sort/Group 列必须紧跟在 Eq/Join 前缀之后，中间不能有 Range 列。
	//   Range 列会截断 B-Tree 的有序性，其后的列无法保证顺序。
	sortCost := 0.0
	if table != nil {
		canProvideSort := false
		canProvideGroup := false
		rangeEncountered := false
		for _, col := range index.Columns {
			switch col.Type {
			case CandidateIndexColumnTypeEq, CandidateIndexColumnTypeJoin, CandidateIndexColumnTypeIn:
				// Eq/Join/In 列产生常量前缀，不截断有序性
			case CandidateIndexColumnTypeRange, CandidateIndexColumnTypeSubqueryIn:
				rangeEncountered = true
			case CandidateIndexColumnTypeSort:
				if !rangeEncountered {
					canProvideSort = true
				}
			case CandidateIndexColumnTypeGroup:
				if !rangeEncountered {
					canProvideGroup = true
				}
			}
		}

		needsSort := !canProvideSort && table.HasOrderBy()
		needsGroup := !canProvideGroup && table.HasGroupBy()

		if needsSort || needsGroup {
			sortBufferSize := getSortBufferSize(ctx.DB)
			sortBufferRows := calcSortBufferRows(sortBufferSize, sortRowSizeBytes(tableInfo))
			rows := int64(estimatedRows)
			if rows < 1 {
				rows = 1
			}
			sortCost = estimateSortCost80(ctx, rows, sortBufferRows)
		}
	}

	return pathCost.TotalCost + sortCost
}
