package cost

import (
	"fmt"
	"math"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// JOIN 成本估算、ORDER BY/GROUP BY 优化

type tableColumn struct {
	TableL  string // Table name or alias (empty if not specified)
	TableO  string // True table name (without alias)
	ColumnO string // Column name
	ColumnL string
}

func (ci *tableColumn) matchTable(tableName string) bool {
	return ci.TableL == tableName || ci.TableO == tableName
}

// extractJoinColumnsCustom extracts column names from JOIN ON expression
func extractJoinColumnsCustom(expr parser.ExprNode) []tableColumn {
	var cols []tableColumn
	extractJoinColumnsRecursionCustom(expr, &cols)
	return cols
}

func extractJoinColumnsRecursionCustom(expr parser.ExprNode, cols *[]tableColumn) {
	if expr == nil {
		return
	}

	switch e := expr.(type) {
	case *parser.ColumnNameExpr:
		colInfo := tableColumn{
			ColumnO: e.Name.ActualName().O,
			ColumnL: e.Name.ActualName().L,
			TableO:  e.Name.ActualTable().O,
			TableL:  e.Name.Table.L,
		}
		*cols = append(*cols, colInfo)
	case *parser.BinaryOperationExpr:
		extractJoinColumnsRecursionCustom(e.L, cols)
		extractJoinColumnsRecursionCustom(e.R, cols)
	case *parser.ParenthesesExpr:
		extractJoinColumnsRecursionCustom(e.Expr, cols)
	}
}

// ==============================================================================
// JOIN Cost Calculation
// ==============================================================================

// evaluateJoinIndexBenefit evaluates if indexes can optimize JOIN
func evaluateJoinIndexBenefit(ctx *costContext, indexes []*db.VirtualIndex, table *explain.VirtualTable,
	tableInfo TableInfoMap, opts *CostEstimateOptions) *JoinCost {

	multiCost := evaluateTableJoinCost(ctx, indexes, table, tableInfo, opts)
	if multiCost == nil || len(multiCost.Tables) == 0 {
		return nil
	}

	// Convert MultiTableJoinCost to legacy JoinCost
	return &JoinCost{
		JoinMethod: multiCost.JoinAlgorithm,
		OutputRows: multiCost.TotalRows,
		IOCost:     multiCost.TotalIOCost,
		CPUCost:    multiCost.TotalCPUCost,
		TotalCost:  multiCost.TotalCost,
		Details:    multiCost.Details,
	}
}

// EvaluateMultiTableJoinCost evaluates JOIN cost for multiple tables
// Following MySQL's Nested Loop Join cost model:
//
//	Total Cost = driver_table_cost + driver_rows × Σ(inner_table_lookup_cost)
//
// MySQL JOIN optimization key concepts:
//  1. Access Type: const > eq_ref > ref > range > index > ALL
//  2. Driver Table: usually the table with fewer rows after filtering
//  3. Inner Table: accessed once per driver row, needs good index
//
// For each table, we determine:
//   - AccessType: based on index availability and uniqueness
//   - Rows per lookup: 1 for eq_ref, N for ref, all for ALL
//   - Cost per lookup: index traversal + row read + evaluation
func evaluateTableJoinCost(ctx *costContext, indexes []*db.VirtualIndex, table *explain.VirtualTable,
	tableInfo TableInfoMap, opts *CostEstimateOptions) *MultiTableJoinCost {

	if table == nil {
		return nil
	}

	subTables := table.Children
	if len(subTables) < 2 {
		return nil
	}

	// Evaluate access info for each table
	var tableAccessList []*TableAccessInfo
	for _, tb := range subTables {
		tbn := tb.GetTable()
		if tbn == nil {
			subCost := estimateSubTableCost80(ctx, indexes, tb, tableInfo, 0, opts)
			tableAccessList = append(tableAccessList, &TableAccessInfo{
				TableName:     tb.GetNameL(),
				RealTableName: tb.GetRealNameL(),
				AccessType:    subCost.InnerQueryCost.AccessMethod,
				Rows:          subCost.InnerQueryCost.EstimatedRows,
				Filtered:      subCost.InnerQueryCost.Filtered,
				IOCost:        subCost.IOCost,
				CPUCost:       subCost.CPUCost,
				TotalCost:     subCost.TotalCost,
			})
		} else {
			// real table
			joinCols := []string{}
			tInfo := tableInfo.GetTableInfoByName(tbn.GetNameL(), tbn.GetNameO())
			table.JoinFields.ForEach(func(fed *explain.VirtualField) bool {
				if fed.FieldType == explain.VFieldJoinOn {
					if fed.Table() == tbn.Name.L {
						joinCols = append(joinCols, fed.Name())
					}
				} else if fed.FieldType == explain.VFieldUsing {
					joinCols = append(joinCols, fed.Name())
				}
				return true
			})
			accessInfo := evaluateTableAccessForJoin(ctx, tb.GetRealNameL(), tb.GetNameL(), joinCols, indexes, tInfo)
			tableAccessList = append(tableAccessList, accessInfo)
		}
	}

	if len(tableAccessList) == 0 {
		return nil
	}

	// Calculate multi-table JOIN cost using Nested Loop model
	return calculateNestedLoopJoinCost(tableAccessList)
}

// evaluateTableAccessForJoin evaluates access method for a single table in JOIN
func evaluateTableAccessForJoin(ctx *costContext, tableName, alias string, joinCols []string,
	indexes []*db.VirtualIndex, tableInfo *db.TableInfo) *TableAccessInfo {

	info := &TableAccessInfo{
		TableName:     alias,
		RealTableName: tableName,
		AccessType:    AccessMethodTableScan, // Default to full table scan
		Rows:          1,
		Filtered:      100.0,
	}

	tableRows := int64(0)
	if tableInfo != nil {
		tableRows = tableInfo.GetTableRows()
		info.Rows = tableRows
	}

	if len(joinCols) == 0 {
		// No JOIN condition on this table - likely the driver table
		info.IsDriver = true
		info.Details = "Driver table (no JOIN condition)"
		if tableInfo != nil {
			info.IOCost = float64(tableRows)*0.051 + float64(tableInfo.GetTotalPages())*ctx.Cost.MemoryBlockReadCost
			info.CPUCost = float64(tableRows) * ctx.Cost.RowEvaluateCost
			info.TotalCost = info.IOCost + info.CPUCost
		}
		return info
	}

	// Find best index for JOIN columns
	var bestIndex *db.VirtualIndex
	var bestAccessType AccessMethod = AccessMethodTableScan
	var bestAvgRowsPerKey float64 = 0
	var isVirtualIndex bool

	// Check existing indexes
	if tableInfo != nil {
		existingIndexes := tableInfo.GetStats().GetIndexes()
		for _, idx := range existingIndexes {
			if len(idx.Columns) == 0 {
				continue
			}
			leadingCol := idx.Columns[0].Name

			for _, joinCol := range joinCols {
				if !strings.EqualFold(leadingCol, joinCol) {
					continue
				}

				info.PossibleKeys = append(info.PossibleKeys, idx.Name)

				var avgRowsPerKey float64 = 1.0
				var accessType AccessMethod

				if idx.IsUnique || idx.IsPrimary {
					// Unique index: eq_ref (1 row per lookup)
					accessType = AccessMethodIndexEqRef
					avgRowsPerKey = 1.0
				} else if idx.Cardinality > 0 && tableRows > 0 {
					// Non-unique index: ref (N rows per lookup)
					accessType = AccessMethodIndexRef
					avgRowsPerKey = float64(tableRows) / float64(idx.Cardinality)
				} else {
					accessType = AccessMethodIndexRef
					avgRowsPerKey = 10.0 // Default estimate
				}

				// Select best index (prefer eq_ref, then lowest rows)
				if bestIndex == nil ||
					accessType < bestAccessType ||
					(accessType == bestAccessType && avgRowsPerKey < bestAvgRowsPerKey) {
					bestIndex = indexStatsToVirtualIndex(tableName, idx, tableInfo.GetStats())
					bestAccessType = accessType
					bestAvgRowsPerKey = avgRowsPerKey
					isVirtualIndex = false
				}
			}
		}
	}

	// Check virtual indexes
	for _, idx := range indexes {
		if len(idx.ColumnsL) == 0 {
			continue
		}
		// Check if index is for this table
		if idx.TableL != "" && !strings.EqualFold(idx.TableL, tableName) {
			continue
		}

		leadingCol := idx.ColumnsL[0]

		for _, joinCol := range joinCols {
			if !strings.EqualFold(leadingCol, joinCol) {
				continue
			}

			info.PossibleKeys = append(info.PossibleKeys, idx.Name+"(virtual)")

			var avgRowsPerKey float64 = 1.0
			var accessType AccessMethod

			if idx.IsUnique || idx.IsPrimary {
				accessType = AccessMethodIndexEqRef
				avgRowsPerKey = 1.0
			} else if idx.Statistics.AvgRowsPerKey > 0 {
				accessType = AccessMethodIndexRef
				avgRowsPerKey = idx.Statistics.AvgRowsPerKey
			} else {
				accessType = AccessMethodIndexRef
				avgRowsPerKey = 10.0
			}

			if bestIndex == nil ||
				accessType < bestAccessType ||
				(accessType == bestAccessType && avgRowsPerKey < bestAvgRowsPerKey) {
				bestIndex = idx
				bestAccessType = accessType
				bestAvgRowsPerKey = avgRowsPerKey
				isVirtualIndex = true
			}
		}
	}

	// Calculate cost based on access type
	if bestIndex != nil {
		info.AccessType = bestAccessType
		info.Key = bestIndex.Name
		if isVirtualIndex {
			info.Key += "(virtual)"
		}
		info.Rows = int64(math.Ceil(bestAvgRowsPerKey))
		if info.Rows < 1 {
			info.Rows = 1
		}

		// Calculate cost per lookup
		treeHeight := bestIndex.Statistics.TreeHeight
		switch bestAccessType {
		case AccessMethodIndexEqRef:
			// eq_ref: 1 index lookup + 1 row read
			info.IOCost = float64(treeHeight)*ctx.Cost.MemoryBlockReadCost + ctx.Cost.MemoryBlockReadCost
			info.CPUCost = ctx.Cost.RowEvaluateCost
			info.Details = fmt.Sprintf("eq_ref on %s (unique index, 1 row per lookup)", info.Key)

		case AccessMethodIndexRef:
			// ref: 1 index lookup + N row reads
			// 索引叶子页扫描成本（MySQL方式：按页计算）
			// 预估需要扫描的索引页数 = rows × LeafPages / totalRows
			leafPages := float64(bestIndex.Statistics.LeafPages)
			scanPages := math.Ceil(float64(info.Rows) * leafPages / float64(tableRows))
			if scanPages < 1 {
				scanPages = 1
			}
			info.IOCost = float64(treeHeight)*ctx.Cost.MemoryBlockReadCost + scanPages*ctx.Cost.IOBlockReadCost
			info.CPUCost = float64(info.Rows) * ctx.Cost.RowEvaluateCost
			info.Details = fmt.Sprintf("ref on %s (~%.1f rows per lookup)", info.Key, bestAvgRowsPerKey)

		case AccessMethodIndexRangeScan:
			// 索引叶子页扫描成本（MySQL方式：按页计算）
			leafPages := float64(bestIndex.Statistics.LeafPages)
			scanPages := math.Ceil(float64(info.Rows) * leafPages / float64(tableRows))
			if scanPages < 1 {
				scanPages = 1
			}
			info.IOCost = float64(treeHeight)*ctx.Cost.MemoryBlockReadCost + scanPages*ctx.Cost.IOBlockReadCost
			info.CPUCost = float64(info.Rows) * ctx.Cost.RowEvaluateCost
			info.Details = fmt.Sprintf("range on %s", info.Key)
		}

		info.TotalCost = info.IOCost + info.CPUCost
	} else {
		// No index available - full table scan per lookup (worst case)
		info.AccessType = AccessMethodTableScan
		if tableInfo != nil {
			info.IOCost = float64(tableRows)*0.051 + float64(tableInfo.GetTotalPages())*ctx.Cost.MemoryBlockReadCost
			info.CPUCost = float64(tableRows) * ctx.Cost.RowEvaluateCost
			info.TotalCost = info.IOCost + info.CPUCost
			info.Rows = tableRows
		}
		info.Details = fmt.Sprintf("ALL (no usable index on %v)", joinCols)
	}

	return info
}

// calculateNestedLoopJoinCost calculates total cost for Nested Loop Join
// MySQL's cost formula: cost = outer_cost + outer_rows × inner_cost
func calculateNestedLoopJoinCost(tables []*TableAccessInfo) *MultiTableJoinCost {
	if len(tables) == 0 {
		return nil
	}

	result := &MultiTableJoinCost{
		Tables:        tables,
		JoinAlgorithm: JoinMethodNestedLoopJoin,
	}

	// First table is driver (outer loop)
	driver := tables[0]
	driver.IsDriver = true

	result.DriverCost = driver.TotalCost
	result.TotalIOCost = driver.IOCost
	result.TotalCPUCost = driver.CPUCost
	result.TotalCost = driver.TotalCost

	// Running count of rows from driver
	currentRows := driver.Rows

	// Process inner tables (inner loops)
	var innerDetails []string
	for i := 1; i < len(tables); i++ {
		inner := tables[i]

		// Cost = previous_rows × lookup_cost
		innerTotalCost := float64(currentRows) * inner.TotalCost
		innerIOCost := float64(currentRows) * inner.IOCost
		innerCPUCost := float64(currentRows) * inner.CPUCost

		result.TotalIOCost += innerIOCost
		result.TotalCPUCost += innerCPUCost
		result.TotalCost += innerTotalCost
		result.InnerCost += inner.TotalCost

		// Update row count: current_rows × rows_per_lookup
		currentRows = currentRows * inner.Rows

		innerDetails = append(innerDetails, fmt.Sprintf("%s(%s)", inner.TableName, inner.AccessType))
	}

	result.TotalRows = currentRows

	// Build summary
	result.Details = fmt.Sprintf("Nested Loop Join: %s(%s) → %s, total_rows=%d",
		driver.TableName, driver.AccessType,
		strings.Join(innerDetails, " → "),
		result.TotalRows)

	return result
}

// ==============================================================================
// ORDER BY / GROUP BY Optimization
// ==============================================================================

func indexCanOptimizeOrderGroupItems(vindexes []*db.VirtualIndex, items *explain.VirtualFieldSet,
	tableInfo TableInfoMap) []*db.VirtualIndex {

	return indexCanOptimizeOrderGroupItemsWithPrefix(vindexes, items, nil, tableInfo)
}

func indexCanOptimizeOrderGroup(vindexes []*db.VirtualIndex, table *explain.VirtualTable,
	items *explain.VirtualFieldSet, tableInfo TableInfoMap) []*db.VirtualIndex {

	dnf := table.GetWhereDNF()
	eqCols := collections.NewSet[string]() // 条件中的等值列

	// 如果条件中存在OR，则跳过
	if dnf != nil {
		if len(dnf.Conjuncts) > 1 {
			return nil
		}
		cnf := dnf.Conjuncts[0]
		conds := cnf.GetEqConds() // tableL = "", 因为这里没有Children，所以这里的条件不会有其他表
		for _, cond := range conds {
			eqCols.Add(cond.ColumnL)
		}
	}

	matchedIndexes := []*db.VirtualIndex{}
	fields := items.All()
	for _, idx := range vindexes {
		match := true
		j := 0
		for i := 0; i < len(fields); { // 循环排序分组列
			if j >= len(idx.ColumnsL) { // 如果索引已经遍历完而排序分组列还没有，则匹配失败
				match = false
				break
			}
			if fields[i].Name() != idx.ColumnsL[j] {
				if eqCols.Contains(idx.ColumnsL[j]) { // 如果索引列在等值列中，则跳过
					j++
					continue
				}
				match = false
				break
			}
			i++
			j++
		}
		if match {
			matchedIndexes = append(matchedIndexes, idx)
		}
	}
	return matchedIndexes
}

// indexCanOptimizeOrderGroupItemsWithPrefix 检查索引是否可以优化 ORDER BY/GROUP BY
// 支持带等值前缀的情况：当索引的前缀列有等值条件时，后续列可用于排序
//
// 例如：索引 (status, city)，WHERE status = 1，GROUP BY city
// - status 是等值条件，所以扫描出的行已按 city 排序
// - 因此 GROUP BY city 可以利用索引顺序，不需要额外排序
//
// equalityPrefixCols: WHERE 条件中的等值列（小写），如 ["status"]
func indexCanOptimizeOrderGroupItemsWithPrefix(vindexes []*db.VirtualIndex,
	items *explain.VirtualFieldSet,
	equalityPrefixCols []string, tableInfo TableInfoMap) []*db.VirtualIndex {

	if items.Len() == 0 {
		return nil
	}

	item0 := items.Get(0)
	tbl0, col0 := item0.TableColumn(), item0.Name()
	if col0 == "" {
		return nil
	}

	// 构建等值前缀列的集合
	equalitySet := make(map[string]bool)
	for _, col := range equalityPrefixCols {
		equalitySet[col] = true
	}

	indexes := collections.NewSlice[*db.VirtualIndex]()
	for _, idx := range vindexes {
		// 当 tbl0 为空时（SQL 中未指定表名），跳过表名匹配
		tableMatches := tbl0 == "" || idx.TableL == tbl0
		if !tableMatches || len(idx.ColumnsL) == 0 {
			continue
		}

		// 找到索引中 ORDER BY/GROUP BY 列开始的位置
		// 跳过连续的等值前缀列
		startIdx := 0
		for startIdx < len(idx.ColumnsL) && equalitySet[idx.ColumnsL[startIdx]] {
			startIdx++
		}

		// 检查第一个 ORDER BY/GROUP BY 列是否在等值前缀之后
		if startIdx < len(idx.ColumnsL) && idx.ColumnsL[startIdx] == col0 {
			indexes.Append(idx)
		}
	}

	// 检查后续的 ORDER BY/GROUP BY 列
	for i := 1; i < items.Len(); i++ {
		if indexes.Len() == 0 {
			return nil
		}

		itemx := items.Get(i)
		tbl, col := itemx.TableColumn(), itemx.Name()
		// 当 tbl0 为空时，后续列的表名也应该为空或一致
		if col == "" || (tbl0 != "" && tbl != tbl0) {
			return nil
		}

		indexes.For(func(index int, value *db.VirtualIndex) bool {
			// 计算这个索引的等值前缀长度
			startIdx := 0
			for startIdx < len(value.ColumnsL) && equalitySet[value.ColumnsL[startIdx]] {
				startIdx++
			}

			expectedColIdx := startIdx + i
			if expectedColIdx >= len(value.ColumnsL) || value.ColumnsL[expectedColIdx] != col {
				indexes.RemoveAt(index)
				return false
			}
			return true
		})
	}
	return indexes.Data()
}
