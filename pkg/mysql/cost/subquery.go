package cost

import (
	"fmt"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// 子查询成本估算、类型检测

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
func estimateSubqueryCost80(ctx *costContext, outerTable *explain.VirtualTable,
	indexes []*db.VirtualIndex, subTable *explain.VirtualTable,
	tableInfo TableInfoMap, outerRows int64, opts *CostEstimateOptions) *SubqueryCost {

	if subTable == nil {
		return nil
	}

	subCost := &SubqueryCost{
		OuterRows: outerRows,
	}

	// 获取子查询表的统计信息
	// 使用 FindTableStatsForSubquery 来正确解析别名和派生表
	subStats := findTableStatsForSubquery(subTable, tableInfo)
	if subStats == nil {
		return nil
	}

	// 检测子查询类型和是否相关
	subCost.IsCorrelated = isCorrelatedSubquery(outerTable, subTable)
	subCost.SubqueryType = detectSubqueryType(subTable)

	// 递归估算子查询内部的成本
	innerCost := EstimateCost80ForNewIndex(ctx.DB, indexes, subTable, tableInfo, opts)
	subCost.InnerQueryCost = innerCost

	if innerCost != nil {
		subCost.SubqueryRows = innerCost.EstimatedRows
	} else if subStats.TotalRows >= 0 {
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
			subCost.CPUCost = float64(outerRows) * float64(subCost.SubqueryRows) * ctx.Cost.RowEvaluateCost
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
		subCost.MaterializeCost += ctx.Cost.DiskTempTableCreateCost
		// 写入数据成本
		subCost.MaterializeCost += float64(subCost.SubqueryRows) * ctx.Cost.DiskTempTableRowCost

		// 查找成本（对于IN子查询，外层每行查找一次）
		switch subCost.SubqueryType {
		case SubqueryTypeIn:
			// 假设物化后建立哈希索引，查找成本很低
			subCost.LookupCost = float64(outerRows) * ctx.Cost.KeyCompareCost
		case SubqueryTypeExists:
			// EXISTS只需检查是否存在
			subCost.LookupCost = ctx.Cost.KeyCompareCost
		}

		subCost.IOCost = subCost.MaterializeCost
		subCost.CPUCost = subCost.LookupCost
		subCost.TotalCost = subCost.IOCost + subCost.CPUCost
		subCost.Details = fmt.Sprintf("Materialized subquery: %d rows, lookup %d times",
			subCost.SubqueryRows, outerRows)
	}

	return subCost
}

// estimateSubTableCost80 估算subTable的成本
func estimateSubTableCost80(ctx *costContext, indexes []*db.VirtualIndex, subTable *explain.VirtualTable,
	tableInfo TableInfoMap, outerRows int64, opts *CostEstimateOptions) *SubqueryCost {

	if subTable == nil {
		return nil
	}

	// 递归估算子表的成本
	innerCost := estimateCost80ForNewIndex(ctx, indexes, subTable, tableInfo, opts)
	if innerCost == nil {
		return nil
	}

	return &SubqueryCost{
		OuterRows:      outerRows,
		SubqueryType:   SubqueryTypeDerived,
		InnerQueryCost: innerCost,
		SubqueryRows:   innerCost.EstimatedRows,
		IOCost:         innerCost.IOCost,
		CPUCost:        innerCost.CPUCost,
		TotalCost:      innerCost.TotalCost,
		Details:        fmt.Sprintf("Subtable: %d rows", innerCost.EstimatedRows),
	}
}

// ==============================================================================
// Subquery Type Detection
// ==============================================================================

// isCorrelatedSubquery 检查子查询是否为相关子查询
//
// 相关子查询的特征：
// - 子查询的WHERE条件引用了外层查询的列
// - 典型形式：WHERE inner.col = outer.col
func isCorrelatedSubquery(outerTable *explain.VirtualTable, subTable *explain.VirtualTable) bool {
	if subTable == nil {
		return false
	}

	whereExpr := subTable.GetWhereExpr()
	if whereExpr == nil {
		return false
	}

	tables := extractBaseTablesFromExpr(whereExpr)
	for tableName := range tables {
		if outerTable.IsTable(tableName) {
			return true
		}
	}

	return false
}

// detectSubqueryType 检测子查询类型
func detectSubqueryType(subTable *explain.VirtualTable) SubqueryType {
	if subTable == nil {
		return SubqueryTypeScalar
	}

	// 通过AST节点的上下文判断子查询类型
	// 由于SQLAbstractTable不直接包含子查询类型信息，
	// 这里根据子查询的结构特征进行推断

	// 如果有LIMIT 1，可能是标量子查询
	if limit := subTable.Limit; limit != nil {
		return SubqueryTypeScalar
	}

	// 如果SELECT只有一个字段，可能是标量或IN子查询
	if fields := subTable.SelectFields; fields != nil && fields.Len() == 1 {
		// 默认假设是IN子查询（最常见的情况）
		return SubqueryTypeIn
	}

	// 默认返回标量类型
	return SubqueryTypeScalar
}

// ==============================================================================
// Subquery Table Statistics Lookup
// ==============================================================================

// findTableStatsForSubquery finds table statistics for a subquery considering aliases
// It uses GetBaseTableInfo() to resolve aliases and trace to the actual table
func findTableStatsForSubquery(subTable *explain.VirtualTable,
	tableInfo TableInfoMap) *db.TableStats {
	if subTable == nil || tableInfo.Len() == 0 {
		return nil
	}

	// 1. Try to find stats using the actual table name
	if tn := subTable.GetTable(); tn != nil {
		if stats := tableInfo.GetTableStat(tn.Name.L); stats != nil {
			return stats
		}
		// Also try with original case
		if stats := tableInfo.GetTableStat(tn.Name.O); stats != nil {
			return stats
		}
	}

	// 2. Try to find stats using the alias
	if asName := subTable.GetAsNameL(); asName != "" {
		if stats := tableInfo.GetTableStat(asName); stats != nil {
			return stats
		}
	}

	return nil
}

// extractBaseTablesFromExpr extracts all base table names from an expression using GetBaseTableInfo()
func extractBaseTablesFromExpr(expr parser.ExprNode) map[string]bool {
	tables := make(map[string]bool)
	extractBaseTablesRecursive(expr, tables)
	return tables
}

func extractBaseTablesRecursive(expr parser.ExprNode, tables map[string]bool) {
	if expr == nil {
		return
	}

	switch e := expr.(type) {
	case *parser.ColumnNameExpr:
		// Use GetBaseTableInfo() to trace to the actual base table
		_, baseTable, _ := e.Name.GetBaseTableInfo()
		if baseTable.L != "" {
			tables[baseTable.L] = true
		}
		// Also add original table reference
		if e.Name.Table.L != "" {
			tables[e.Name.Table.L] = true
		}

	case *parser.BinaryOperationExpr:
		extractBaseTablesRecursive(e.L, tables)
		extractBaseTablesRecursive(e.R, tables)

	case *parser.ParenthesesExpr:
		extractBaseTablesRecursive(e.Expr, tables)

	case *parser.PatternInExpr:
		extractBaseTablesRecursive(e.Expr, tables)
		for _, item := range e.List {
			extractBaseTablesRecursive(item, tables)
		}

	case *parser.BetweenExpr:
		extractBaseTablesRecursive(e.Expr, tables)
		extractBaseTablesRecursive(e.Left, tables)
		extractBaseTablesRecursive(e.Right, tables)

	case *parser.UnaryOperationExpr:
		extractBaseTablesRecursive(e.V, tables)

	case *parser.IsNullExpr:
		extractBaseTablesRecursive(e.Expr, tables)

	case *parser.IsTruthExpr:
		extractBaseTablesRecursive(e.Expr, tables)

	case *parser.PatternLikeOrIlikeExpr:
		extractBaseTablesRecursive(e.Expr, tables)
		extractBaseTablesRecursive(e.Pattern, tables)

	case *parser.FuncCallExpr:
		for _, arg := range e.Args {
			extractBaseTablesRecursive(arg, tables)
		}
	}
}
