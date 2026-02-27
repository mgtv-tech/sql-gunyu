package optimizer

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// indexColumn 候选索引列
type indexColumn struct {
	name        string
	selectivity float64
	colType     string // eq, range, order, group, select, pushdown
}

// classifiedColumns 从 conjuncts 中分类出的列
type classifiedColumns struct {
	eqCols     []indexColumn // 等值列，按选择性降序
	rangeCols  []indexColumn // 范围列，按选择性降序
	sortCols   []indexColumn // ORDER BY 列，保持原序
	groupCols  []indexColumn // GROUP BY 列，保持原序
	selectCols []indexColumn // SELECT 列（排除已在上述分类中的列）

	// @TODO: JOIN 列
	// 我认为对于驱动表，join列没有任何意义，反而截断了后面的range列
	// 对于被驱动表，（等值，join）还是（join，等值）理论上是一样的，取决于哪个列的基数更高？
	// joinCols   []indexColumn // JOIN 列，保持原序
}

// classifyColumnsFromConjuncts 从 conjuncts 中提取列，分类为 eq/range/sort/group
// 过滤掉不适合建索引的列（类型、选择性），返回警告 issues
func classifyColumnsFromConjunct(conjunct *explain.Conjunct, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, tableNameL string, config *OptimizeConfig) (*classifiedColumns, []*Issue) {

	cc := &classifiedColumns{}
	var warnings []*Issue
	seen := make(map[string]explain.OpConditionCode)

	// 从 conjuncts 收集等值和范围条件列
	if conjunct.OpConditions == nil {
		return cc, warnings
	}

	for _, op := range conjunct.OpConditions.Data() {
		if op.TableL != "" && !strings.EqualFold(op.TableL, tableNameL) {
			continue
		}
		colNameL := strings.ToLower(op.ColumnL)
		code, ok := seen[colNameL]
		if op.Pushdown || (ok && code <= op.Code) {
			continue
		}

		// 列类型校验
		dataType := getColumnDataType(tableInfo, colNameL)
		if isUnsupportedIndexColumnType(dataType) {
			warnings = append(warnings, &Issue{
				ID:       nextIssueID("OPT"),
				Source:   SourceExplain,
				Category: IssueCategoryIndex,
				Type:     IssueIndexNotUsed,
				Severity: SeverityInfo,
				Table:    pt.GetRealNameO(),
				Columns:  []string{op.ColumnL},
				Message: locale.Localize("", OptUnsupportedColTypeMessage, map[string]interface{}{
					"Table": pt.GetRealNameO(), "Column": op.ColumnL, "DataType": dataType,
				}),
			})
			continue
		}

		// 列选择性校验
		selectivity := getColumnSelectivity(tableInfo, colNameL)
		if config != nil && config.MinColumnSelectivity > 0 &&
			selectivity < config.MinColumnSelectivity {
			warnings = append(warnings, &Issue{
				ID:       nextIssueID("OPT"),
				Source:   SourceExplain,
				Category: IssueCategoryIndex,
				Type:     IssuePoorSelectivity,
				Severity: SeverityInfo,
				Table:    pt.GetRealNameO(),
				Columns:  []string{op.ColumnL},
				Message: locale.Localize("", OptLowSelectivityColMessage, map[string]interface{}{
					"Table": pt.GetRealNameO(), "Column": op.ColumnL,
					"Selectivity": fmt.Sprintf("%.2f%%", selectivity*100),
				}),
			})
			continue
		}

		seen[colNameL] = op.Code
		switch op.Code {
		case explain.OpConditionCodeEq:
			cc.eqCols = append(cc.eqCols, indexColumn{
				name: op.ColumnL, selectivity: selectivity, colType: "eq",
			})
		case explain.OpConditionCodeRange, explain.OpConditionCodeIn:
			cc.rangeCols = append(cc.rangeCols, indexColumn{
				name: op.ColumnL, selectivity: selectivity, colType: "range",
			})
		}
	}

	// 等值列按选择性降序排序
	sort.Slice(cc.eqCols, func(i, j int) bool {
		return cc.eqCols[i].selectivity > cc.eqCols[j].selectivity
	})

	// 范围列按选择性降序排序
	sort.Slice(cc.rangeCols, func(i, j int) bool {
		return cc.rangeCols[i].selectivity > cc.rangeCols[j].selectivity
	})

	// 收集 ORDER BY 列
	if pt.OrderFields != nil {
		for _, f := range pt.OrderFields.All() {
			if f.Column == nil {
				continue
			}
			tbl := f.Column.Table.L
			if f.Column.ResolvedTable.L != "" {
				tbl = f.Column.ResolvedTable.L
			}
			if !strings.EqualFold(tbl, tableNameL) {
				continue
			}
			colName := f.Column.Name.L
			if f.Column.ResolvedName.L != "" {
				colName = f.Column.ResolvedName.L
			}
			colType := "order"
			if f.FieldType&explain.VFieldOrderDesc != 0 {
				colType = "order_desc"
			}
			cc.sortCols = append(cc.sortCols, indexColumn{
				name: colName, colType: colType,
			})
		}
	}

	// 收集 GROUP BY 列（仅当没有 ORDER BY 时）
	if len(cc.sortCols) == 0 && pt.GroupFields != nil {
		for _, f := range pt.GroupFields.All() {
			if f.Column == nil {
				continue
			}
			tbl := f.Column.Table.L
			if f.Column.ResolvedTable.L != "" {
				tbl = f.Column.ResolvedTable.L
			}
			if !strings.EqualFold(tbl, tableNameL) {
				continue
			}
			colName := f.Column.Name.L
			if f.Column.ResolvedName.L != "" {
				colName = f.Column.ResolvedName.L
			}
			cc.groupCols = append(cc.groupCols, indexColumn{
				name: colName, colType: "group",
			})
		}
	}

	// 收集 SELECT 列（排除已在 eq/range/sort/group 中的列）
	collectSelectCols(cc, pt, tableInfo, tableNameL, seen)

	return cc, warnings
}

// collectSelectCols 收集 SELECT 列（排除已在 eq/range/sort/group 中的列）
func collectSelectCols(cc *classifiedColumns, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, tableNameL string, seen map[string]explain.OpConditionCode) {
	if pt.SelectFields == nil {
		return
	}
	for _, f := range pt.SelectFields.All() {
		if f.Column != nil {
			tbl := f.Table()
			if tbl != "" && !strings.EqualFold(tbl, tableNameL) {
				continue
			}
			colNameL := f.Name()
			if _, ok := seen[colNameL]; ok {
				continue
			}
			dataType := getColumnDataType(tableInfo, colNameL)
			if isUnsupportedIndexColumnType(dataType) {
				continue
			}
			seen[colNameL] = explain.OpConditionCodeOther
			cc.selectCols = append(cc.selectCols, indexColumn{
				name: colNameL, colType: "select",
			})
		} else if len(f.Columns) > 0 {
			for _, col := range f.Columns {
				tbl := col.GetTableNameL()
				if tbl != "" && !strings.EqualFold(tbl, tableNameL) {
					continue
				}
				colNameL := col.GetColumnNameL()
				if _, ok := seen[colNameL]; ok {
					continue
				}
				dataType := getColumnDataType(tableInfo, colNameL)
				if isUnsupportedIndexColumnType(dataType) {
					continue
				}
				seen[colNameL] = explain.OpConditionCodeOther
				cc.selectCols = append(cc.selectCols, indexColumn{
					name: colNameL, colType: "select",
				})
			}
		}
	}
}

// getCoveringColumns 获取剩余的 order/group/select 列使索引成为覆盖索引
// InnoDB 二级索引叶子节点隐式包含主键列，因此跳过 PK 列以节省索引列名额
func getCoveringColumns(cols []string, table *explain.VirtualTable, maxCols int) []string {
	seen := collections.NewSet[string]()
	for _, col := range cols {
		seen.Add(col)
	}
	unseen := []string{}
	for _, val := range table.AllColumns.Items() {
		// PK 列已隐式包含在二级索引中，无需显式追加
		if table.PKColumns != nil && table.PKColumns.Contains(val) {
			continue
		}
		if !seen.Contains(val) {
			seen.Add(val)
			unseen = append(unseen, val)
		}
		if seen.Len() > maxCols {
			break
		}
	}
	if len(unseen)+len(cols) > maxCols {
		return nil
	}
	return unseen
}

// ==================== ESR/ERS 候选生成 ====================

// generateESRCandidate ESR: [等值列] + [排序列] + [范围列]
func generateESRCandidate(table *explain.VirtualTable, cc *classifiedColumns, config *OptimizeConfig, supportsDescIdx bool) ([]string, []string) {
	cols := generateESRCandidateWithoutRecovering(table, cc, config, supportsDescIdx)

	// 尝试追加覆盖索引列
	maxCols := 10
	if config != nil && config.MaxIndexColumns > 0 {
		maxCols = config.MaxIndexColumns
	}
	return cols, getCoveringColumns(cols, table, maxCols)
}

// generateESRCandidate ESR: [等值列] + [排序列] + [范围列]
func generateESRCandidateWithoutRecovering(table *explain.VirtualTable, cc *classifiedColumns, config *OptimizeConfig, supportsDescIdx bool) []string {
	var cols []string
	seen := make(map[string]bool)

	// 等值列
	for _, c := range cc.eqCols {
		nameL := strings.ToLower(c.name)
		if !seen[nameL] {
			cols = append(cols, c.name)
			seen[nameL] = true
		}
	}

	// 物理约束：
	// - 单个 B+Tree 索引只能提供一种线性有序性
	// - 不可能同时完全满足 GROUP BY 与 ORDER BY 的顺序需求
	sortCols := cc.sortCols
	if len(sortCols) == 0 {
		sortCols = cc.groupCols
	} else {
		if len(cc.groupCols) > 0 {
			// // 检查GROUP列和ORDER列是否一致
			// allEqual := true
			// if len(cc.groupCols) != len(cc.sortCols) {
			// 	allEqual = false
			// } else {
			// 	for i := 0; i < len(cc.groupCols); i++ {
			// 		if cc.groupCols[i].name != cc.sortCols[i].name {
			// 			allEqual = false
			// 			break
			// 		}
			// 	}
			// }
			// if !allEqual {
			// 	// ORDER BY 优先（典型 Top-N / 展示型查询），该场景下，避免 filesort 的收益通常远大于hash group 或 temp table 的额外开销：
			// 	// - 存在 LIMIT
			// 	// - ORDER BY 索引顺序可用（order_prefix_len > 0）
			// 	// - ORDER 索引能够显著减少参与排序的行数
			// 	//
			// 	// GROUP BY 优先（分析 / 聚合型查询），该场景下，使用索引顺序进行 streaming aggregation 可显著降低内存与 CPU 成本
			// 	// - GROUP BY 基数较高（group_cardinality_ratio 高）
			// 	// - 或聚合函数计算成本较重（如 SUM/AVG/复杂表达式）
			// 	//
			// 	// 成本模型兜底，当以上规则均无法明确决策时，对以下候选索引进行完整成本评估：
			// 	//  1. GROUP 优先索引
			// 	//  2. ORDER 优先索引
			// 	//  3. 纯过滤索引（ER）
			// 	// @TODO
			// }
		}
	}
	for i, c := range sortCols {
		nameL := strings.ToLower(c.name)
		if seen[nameL] {
			continue
		}
		// MySQL < 8.0: 遇到排序方向变化时截断
		if !supportsDescIdx && i > 0 {
			prevDesc := sortCols[i-1].colType == "order_desc"
			currDesc := c.colType == "order_desc"
			if prevDesc != currDesc {
				break
			}
		}
		cols = append(cols, c.name)
		seen[nameL] = true
	}

	// 范围列
	for _, c := range cc.rangeCols {
		nameL := strings.ToLower(c.name)
		if !seen[nameL] {
			cols = append(cols, c.name)
			seen[nameL] = true
			break // 范围列只取一个
		}
	}
	return cols
}

// generateERSCandidate ERS: [等值列] + [范围列(最多1个)] + [排序列]
func generateERSCandidate(table *explain.VirtualTable, cc *classifiedColumns, config *OptimizeConfig, supportsDescIdx bool) ([]string, []string) {
	cols := generateERSCandidateWithoutRecovering(table, cc, config, supportsDescIdx)

	// 尝试追加覆盖索引列
	maxCols := 10
	if config != nil && config.MaxIndexColumns > 0 {
		maxCols = config.MaxIndexColumns
	}
	return cols, getCoveringColumns(cols, table, maxCols)
}

// generateERSCandidate ERS: [等值列] + [范围列(最多1个)] + [排序列]
func generateERSCandidateWithoutRecovering(table *explain.VirtualTable, cc *classifiedColumns, config *OptimizeConfig, supportsDescIdx bool) []string {
	var cols []string
	seen := make(map[string]bool)

	// 等值列
	for _, c := range cc.eqCols {
		nameL := strings.ToLower(c.name)
		if !seen[nameL] {
			cols = append(cols, c.name)
			seen[nameL] = true
		}
	}

	// 范围列（最多1个）
	for _, c := range cc.rangeCols {
		nameL := strings.ToLower(c.name)
		if !seen[nameL] {
			cols = append(cols, c.name)
			seen[nameL] = true
			break
		}
	}

	// 排序/分组列
	sortCols := cc.sortCols
	if len(sortCols) == 0 {
		sortCols = cc.groupCols
	}
	for i, c := range sortCols {
		nameL := strings.ToLower(c.name)
		if seen[nameL] {
			continue
		}
		if !supportsDescIdx && i > 0 {
			prevDesc := sortCols[i-1].colType == "order_desc"
			currDesc := c.colType == "order_desc"
			if prevDesc != currDesc {
				break
			}
		}
		cols = append(cols, c.name)
		seen[nameL] = true
	}
	return cols
}

// handleOptimizationScenario 处理索引优化场景（新算法，DB2/DTA 风格）
// 所有 CNF 都有索引覆盖，但可能存在更优方案
// 1. 按每个 conjunct 生成候选索引（快速代价估算）
// 2. 去重、前缀剪枝、贪心集合覆盖
// 3. quickValidateCandidate 快速筛选有价值的候选
// 4. evaluateCombinedCandidates 将所有候选一起做完整代价评估
// 5. 对通过校验的候选生成建议
func handleOptimizationScenario(ctx *AdvisorContext, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, allCNFs []*explain.Conjunct, existingIndexes []*db.VirtualIndex) []*Issue {

	if len(allCNFs) == 0 || tableInfo == nil {
		return nil
	}

	// 前置检查：扫描行数太少，跳过
	if pt.TableAccess != nil && pt.TableAccess.RowsExaminedPerScan < ctx.Config.FullScanRowThreshold {
		return nil
	}

	// 生成候选索引（快速代价估算 + 去重 + 剪枝 + 贪心集合覆盖）
	candidates := candidateIndexesForConjuncts(ctx, pt, tableInfo, allCNFs, existingIndexes)
	if len(candidates) == 0 {
		return nil
	}

	// Phase 1: 快速筛选 — 用 FastEstimate 淘汰明显无价值的候选
	var passed []*candidateIndex
	for _, c := range candidates {
		if quickValidateCandidate(ctx, c, allCNFs, existingIndexes, pt, tableInfo) {
			passed = append(passed, c)
		}
	}
	if len(passed) == 0 {
		return nil
	}

	// Phase 2: 组合代价评估 — 将所有候选索引与现有索引一起评估
	combinedCost, newVIndexes := evaluateCombinedCandidates(ctx, passed, pt, tableInfo)
	if combinedCost == nil || combinedCost.TotalCost <= 0 {
		return nil
	}

	// Phase 3: 用组合代价与 CurrentCost 做整体校验
	// 不再提前中断，低效建议会在 buildIndexSuggestion 中被标记为低优先级
	improvement := float64(0)
	if ctx.CurrentCost != nil && ctx.CurrentCost.TotalCost > 0 {
		improvement = improvementPercent(ctx.CurrentCost.TotalCost, combinedCost.TotalCost)
	}

	// Phase 4: 为每个候选生成建议
	tableNameO := pt.GetRealNameO()
	lang := ctx.Language
	var issues []*Issue

	for i, c := range passed {
		if i >= len(newVIndexes) {
			break
		}

		c.QueryCost = combinedCost
		c.vIndex = newVIndexes[i]
		c.eliminatesFS = !combinedCost.NeedsSorting

		issue := &Issue{
			ID:       nextIssueID("OPT"),
			Source:   SourceExplain,
			Category: IssueCategoryIndex,
			Type:     IssuePoorSelectivity,
			Severity: SeverityWarning,
			Table:    tableNameO,
			Message: locale.Localize(lang, OptBetterIndexFoundMessage, map[string]interface{}{
				"Table":       tableNameO,
				"Improvement": fmt.Sprintf("%.1f", improvement),
			}),
		}

		sug := buildIndexSuggestion(ctx, tableNameO, c, issue)
		if sug != nil {
			issue.Suggestions = append(issue.Suggestions, sug)
		}
		issues = append(issues, issue)
	}

	return issues
}

// buildCandidateIndexFromVirtualIndex 将现有 VirtualIndex 转换为 CandidateIndex，
// 根据 conjunct 中的条件和 VirtualTable 的 ORDER BY/GROUP BY 信息判断每列类型，用于 FastEstimate 比较
func buildCandidateIndexFromVirtualIndex(idx *db.VirtualIndex, conj *explain.Conjunct,
	tableNameL string, table *explain.VirtualTable) *cost.CandidateIndex {
	if idx == nil || len(idx.ColumnsL) == 0 {
		return nil
	}

	// 构建 conjunct 中列的操作类型查找表
	eqCols := make(map[string]bool)
	rangeCols := make(map[string]bool)
	if conj != nil && conj.OpConditions != nil {
		for _, op := range conj.OpConditions.Data() {
			if op.TableL != "" && !strings.EqualFold(op.TableL, tableNameL) {
				continue
			}
			colL := strings.ToLower(op.ColumnL)
			switch op.Code {
			case explain.OpConditionCodeEq:
				eqCols[colL] = true
			case explain.OpConditionCodeRange, explain.OpConditionCodeIn:
				rangeCols[colL] = true
			}
		}
	}

	// 构建 ORDER BY / GROUP BY 列查找表
	sortCols := make(map[string]bool)
	groupCols := make(map[string]bool)
	if table != nil {
		if table.OrderFields != nil {
			table.OrderFields.ForEach(func(f *explain.VirtualField) bool {
				if name := f.Name(); name != "" {
					sortCols[name] = true
				}
				return true
			})
		}
		if table.GroupFields != nil {
			table.GroupFields.ForEach(func(f *explain.VirtualField) bool {
				if name := f.Name(); name != "" {
					groupCols[name] = true
				}
				return true
			})
		}
	}

	var cols []cost.CandidateIndexColumn
	for _, colL := range idx.ColumnsL {
		var colType cost.CandidateIndexColumnType
		switch {
		case eqCols[colL]:
			colType = cost.CandidateIndexColumnTypeEq
		case rangeCols[colL]:
			colType = cost.CandidateIndexColumnTypeRange
		case groupCols[colL]:
			colType = cost.CandidateIndexColumnTypeGroup
		case sortCols[colL]:
			colType = cost.CandidateIndexColumnTypeSort
		default:
			// 索引列不在条件/排序/分组中，作为尾部列不再贡献
			colType = cost.CandidateIndexColumnTypeSort
		}
		cols = append(cols, cost.CandidateIndexColumn{
			NameL: colL,
			Type:  colType,
		})
	}

	return &cost.CandidateIndex{Columns: cols}
}

// quickValidateCandidate 快速校验候选索引是否值得保留（不做完整代价评估）
// 1. 检查候选是否被现有索引覆盖（前缀或完全匹配）→ false
// 2. 用 FastEstimate 比较候选与覆盖相同 CNF 的最优现有索引 → 改善不显著 false
func quickValidateCandidate(ctx *AdvisorContext, c *candidateIndex,
	cnfs []*explain.Conjunct, existingIndexes []*db.VirtualIndex,
	pt *explain.VirtualTable, tableInfo *db.TableInfo) bool {

	tableNameL := pt.GetRealNameL()

	// 检查候选索引是否被现有索引覆盖（候选是现有索引的前缀或完全匹配）
	candidateColsL := toLowerSlice(c.columnNames)
	for _, idx := range existingIndexes {
		if isPrefixOfL(candidateColsL, idx.ColumnsL) {
			return false
		}
	}

	// 逐 CNF 检查：候选覆盖的每个 CNF 都必须有足够好的现有索引，才拒绝候选。
	// 只要有任何一个 CNF 没有现有索引覆盖或候选对其有显著改善，候选就通过。
	costCtx := buildCostContext(ctx)
	allCNFsCoveredWell := true
	for _, cnfIdx := range c.sourceCNFIdxs {
		if cnfIdx < 0 || cnfIdx >= len(cnfs) {
			continue
		}
		conj := cnfs[cnfIdx]

		// 找到覆盖此 CNF 的最优现有索引代价
		bestExistingCostForCNF := 0.0
		for _, idx := range existingIndexes {
			if !strings.EqualFold(idx.TableL, tableNameL) {
				continue
			}
			if !indexCoversConjunct(idx, conj, tableNameL) {
				continue
			}
			existingCI := buildCandidateIndexFromVirtualIndex(idx, conj, tableNameL, pt)
			if existingCI == nil || len(existingCI.Columns) == 0 {
				continue
			}
			existingSel := cost.FastEstimateSelectivityForCandidate(costCtx, existingCI, tableInfo)
			existingFastCost := cost.FastEstimateForCandidate(costCtx, existingCI, conj, tableInfo, pt, existingSel)
			if bestExistingCostForCNF == 0 || existingFastCost < bestExistingCostForCNF {
				bestExistingCostForCNF = existingFastCost
			}
		}

		// 此 CNF 没有现有索引覆盖，候选有价值
		if bestExistingCostForCNF == 0 {
			allCNFsCoveredWell = false
			break
		}

		// 候选对此 CNF 有显著改善，候选有价值
		if c.fastCost > 0 {
			improvement := improvementPercent(bestExistingCostForCNF, c.fastCost)
			if improvement >= ctx.Config.MinImprovementPercent {
				allCNFsCoveredWell = false
				break
			}
		}
	}

	return !allCNFsCoveredWell
}

// evaluateCombinedCandidates 将所有候选索引与现有索引一起评估，返回组合代价和对应的 VirtualIndex 列表
// 这样 cost model 可以发现 index merge 等多索引协同的执行计划
func evaluateCombinedCandidates(ctx *AdvisorContext, candidates []*candidateIndex,
	pt *explain.VirtualTable, tableInfo *db.TableInfo) (*cost.QueryCost, []*db.VirtualIndex) {

	if len(candidates) == 0 || tableInfo == nil || tableInfo.Stats == nil {
		return nil, nil
	}

	tableName := pt.GetRealNameO()
	existingIndexes := db.TableIndexesInfo2VirtualIndexes(tableInfo.Indexes)
	allIndexes := make([]*db.VirtualIndex, len(existingIndexes), len(existingIndexes)+len(candidates))
	copy(allIndexes, existingIndexes)

	var newVIndexes []*db.VirtualIndex
	for _, c := range candidates {
		vIndex, err := db.CreateVirtualIndex(tableName, c.columnNames, tableInfo.Stats, false)
		if err != nil {
			continue
		}
		allIndexes = append(allIndexes, vIndex)
		newVIndexes = append(newVIndexes, vIndex)
	}

	if len(newVIndexes) == 0 {
		return nil, nil
	}

	tim := &cost.TableInfoMap{TableInfos: ctx.TableInfos}
	opts := cost.DefaultCostEstimateOptions()
	opts.PriorVirtualIndex = true
	opts.IncludeSortGroupCost = true

	qc := cost.EstimateCost80ForNewIndex(ctx.DBCtx, allIndexes, pt, *tim, opts)
	return qc, newVIndexes
}

// ==================== 场景 3: 索引提示 ====================

// evaluateCostWithIndexes 用指定的索引集合评估查询代价
func evaluateCostWithIndexes(ctx *AdvisorContext, indexes []*db.VirtualIndex,
	pt *explain.VirtualTable, tableInfo *db.TableInfo,
	priorVirtual bool) *cost.QueryCost {

	tim := &cost.TableInfoMap{TableInfos: ctx.TableInfos}
	opts := cost.DefaultCostEstimateOptions()
	opts.IncludeSortGroupCost = true
	opts.PriorVirtualIndex = priorVirtual
	return cost.EstimateCost80ForNewIndex(ctx.DBCtx, indexes, pt, *tim, opts)
}

// filterIndexes 根据 hint 过滤索引列表
// keep=true: 只保留 hint 中的索引 (FORCE INDEX 语义)
// keep=false: 排除 hint 中的索引 (IGNORE INDEX 语义)
func filterIndexes(allIndexes []*db.VirtualIndex, hint *indexHintInfo, keep bool) []*db.VirtualIndex {
	var result []*db.VirtualIndex
	for _, idx := range allIndexes {
		isHintIdx := false
		for _, hintName := range hint.IndexNames {
			if strings.EqualFold(idx.Name, hintName) {
				isHintIdx = true
				break
			}
		}
		if keep == isHintIdx {
			result = append(result, idx)
		}
	}
	return result
}

// makeHintDecision 根据三个 cost 值和 hint 类型生成建议
func makeHintDecision(ctx *AdvisorContext, pt *explain.VirtualTable,
	hint *indexHintInfo,
	costWithHint, costWithoutHint, costWithNewIndex *cost.QueryCost,
	newCandidate *candidateIndex) []*Issue {

	lang := ctx.Language
	tableNameO := pt.GetRealNameO()
	indexNames := strings.Join(hint.IndexNames, ", ")

	minImprovement := 5.0
	if ctx.Config != nil {
		minImprovement = ctx.Config.MinImprovementPercent
	}

	if hint.HintType == parser.IndexHintForce {
		return makeForceIndexDecision(ctx, pt, hint, costWithHint, costWithoutHint,
			costWithNewIndex, newCandidate, lang, tableNameO, indexNames, minImprovement)
	}

	if hint.HintType == parser.IndexHintIgnore {
		return makeIgnoreIndexDecision(ctx, pt, hint, costWithHint, costWithoutHint,
			costWithNewIndex, newCandidate, lang, tableNameO, indexNames, minImprovement)
	}

	return nil
}

// makeForceIndexDecision FORCE INDEX 决策逻辑
func makeForceIndexDecision(ctx *AdvisorContext, pt *explain.VirtualTable,
	hint *indexHintInfo,
	costWithHint, costWithoutHint, costWithNewIndex *cost.QueryCost,
	newCandidate *candidateIndex,
	lang, tableNameO, indexNames string, minImprovement float64) []*Issue {

	// 检查新索引是否显著优于 both hint 和 without-hint
	if costWithNewIndex != nil && newCandidate != nil {
		newBetterThanHint := isSignificantlyBetter(costWithNewIndex, costWithHint, minImprovement)
		newBetterThanWithout := isSignificantlyBetter(costWithNewIndex, costWithoutHint, minImprovement)
		if newBetterThanHint && newBetterThanWithout {
			// 新索引最优 → 去掉 FORCE + 创建新索引
			issue := &Issue{
				ID:       nextIssueID("OPT"),
				Source:   SourceExplain,
				Category: IssueCategoryIndex,
				Type:     IssueBadForceIndex,
				Severity: SeverityWarning,
				Table:    tableNameO,
			}
			sug := buildIndexSuggestion(ctx, tableNameO, newCandidate, issue)
			if sug != nil {
				removeAction := &SugAction{
					Type:    SugRemoveForce,
					Message: locale.Localize(lang, OptSugRemoveForceActionMessage, nil),
				}
				sug.Actions = append([]*SugAction{removeAction}, sug.Actions...)
				sug.Message = locale.Localize(lang, OptHintRemoveForceNewIndexMessage, map[string]interface{}{
					"Indexes": indexNames,
				})
				issue.Message = sug.Message
				issue.Detail = sug.Reason
				issue.Suggestions = append(issue.Suggestions, sug)
				return []*Issue{issue}
			}
		}
	}

	// 检查去掉 FORCE 后是否显著更好
	if isSignificantlyBetter(costWithoutHint, costWithHint, minImprovement) {
		sug := &Suggestion{
			ID:    nextSuggestionID(),
			Table: tableNameO,
			Message: locale.Localize(lang, OptHintRemoveForceLetOptimizerMessage, map[string]interface{}{
				"Indexes": indexNames,
			}),
			Actions: []*SugAction{{
				Type:    SugRemoveForce,
				Message: locale.Localize(lang, OptSugRemoveForceActionMessage, nil),
			}},
			Reason: locale.Localize(lang, OptSugRemoveForceReason, map[string]interface{}{
				"Indexes": indexNames,
			}),
			Risk:     locale.Localize(lang, OptSugRemoveForceRisk, nil),
			Cost:     buildCostComparison(costWithHint, costWithoutHint),
			Priority: 7,
		}
		issue := buildIssueWithSuggestion(IssueBadForceIndex, SeverityWarning, tableNameO, sug.Message, sug.Reason, sug)
		return []*Issue{issue}
	}

	// FORCE 有效或无显著差异 → 保持
	sug := &Suggestion{
		ID:    nextSuggestionID(),
		Table: tableNameO,
		Message: locale.Localize(lang, OptHintKeepForceMessage, map[string]interface{}{
			"Indexes": indexNames,
		}),
		Cost:     buildCostComparison(costWithoutHint, costWithHint),
		Priority: 3,
	}
	issue := buildIssueWithSuggestion(IssueBadForceIndex, SeverityNotice, tableNameO, sug.Message, sug.Reason, sug)
	return []*Issue{issue}
}

// makeIgnoreIndexDecision IGNORE INDEX 决策逻辑
func makeIgnoreIndexDecision(ctx *AdvisorContext, pt *explain.VirtualTable,
	hint *indexHintInfo,
	costWithHint, costWithoutHint, costWithNewIndex *cost.QueryCost,
	newCandidate *candidateIndex,
	lang, tableNameO, indexNames string, minImprovement float64) []*Issue {

	// 检查去掉 IGNORE 后是否显著更好（被忽略的索引其实有用）
	if isSignificantlyBetter(costWithoutHint, costWithHint, minImprovement) {
		sug := &Suggestion{
			ID:    nextSuggestionID(),
			Table: tableNameO,
			Message: locale.Localize(lang, OptHintRemoveIgnoreMessage, map[string]interface{}{
				"Indexes": indexNames,
			}),
			Actions: []*SugAction{{
				Type:    SugRewriteSQL,
				Message: locale.Localize(lang, OptSugRemoveIgnoreActionMessage, nil),
			}},
			Reason: locale.Localize(lang, OptSugRemoveIgnoreReason, map[string]interface{}{
				"Indexes": indexNames,
			}),
			Cost:     buildCostComparison(costWithHint, costWithoutHint),
			Priority: 6,
		}
		issue := buildIssueWithSuggestion(IssueBadIgnoreIndex, SeverityWarning, tableNameO, sug.Message, sug.Reason, sug)
		return []*Issue{issue}
	}

	// 检查保持 IGNORE + 新索引是否显著更好
	if costWithNewIndex != nil && newCandidate != nil &&
		isSignificantlyBetter(costWithNewIndex, costWithHint, minImprovement) {
		issue := &Issue{
			ID:       nextIssueID("OPT"),
			Source:   SourceExplain,
			Category: IssueCategoryIndex,
			Type:     IssueBadIgnoreIndex,
			Severity: SeverityWarning,
			Table:    tableNameO,
		}
		sug := buildIndexSuggestion(ctx, tableNameO, newCandidate, issue)
		if sug != nil {
			sug.Message = locale.Localize(lang, OptHintKeepIgnoreNewIndexMessage, map[string]interface{}{
				"Indexes": indexNames,
			})
			issue.Message = sug.Message
			issue.Detail = sug.Reason
			issue.Suggestions = append(issue.Suggestions, sug)
			return []*Issue{issue}
		}
	}

	// IGNORE 合理 → 保持
	sug := &Suggestion{
		ID:    nextSuggestionID(),
		Table: tableNameO,
		Message: locale.Localize(lang, OptHintKeepIgnoreMessage, map[string]interface{}{
			"Indexes": indexNames,
		}),
		Cost:     buildCostComparison(costWithoutHint, costWithHint),
		Priority: 3,
	}
	issue := buildIssueWithSuggestion(IssueBadIgnoreIndex, SeverityNotice, tableNameO, sug.Message, sug.Reason, sug)
	return []*Issue{issue}
}

func buildIssueWithSuggestion(issueType IssueType, severity Severity, table, message, detail string, sug *Suggestion) *Issue {
	issue := &Issue{
		ID:       nextIssueID("OPT"),
		Source:   SourceExplain,
		Category: IssueCategoryIndex,
		Type:     issueType,
		Severity: severity,
		Table:    table,
		Message:  message,
		Detail:   detail,
	}
	if sug != nil {
		sug.IssueID = issue.ID
		if sug.Table == "" {
			sug.Table = table
		}
		issue.Suggestions = append(issue.Suggestions, sug)
	}
	return issue
}

// buildCostComparison 从优化前后的 QueryCost 构建 CostComparison
// Improvement > 0 表示 after 比 before 更优（代价降低）
func buildCostComparison(before, after *cost.QueryCost) *CostComparison {
	if before == nil || after == nil {
		return nil
	}
	improvement := improvementPercent(before.TotalCost, after.TotalCost)
	return &CostComparison{
		Before:      *costSnapshotFromQueryCost(before),
		After:       *costSnapshotFromQueryCost(after),
		Improvement: improvement,
		RowsReduced: rowsReduced(before, after),
	}
}

// isSignificantlyBetter 判断 a 的 cost 是否显著优于 b
// 当 a 相比 b 有 >= minImprovement% 的改善时返回 true
func isSignificantlyBetter(a, b *cost.QueryCost, minImprovement float64) bool {
	if a == nil || b == nil {
		return false
	}
	improvement := improvementPercent(b.TotalCost, a.TotalCost)
	return improvement >= minImprovement
}

// improvementPercent 计算从 oldCost 到 newCost 的性能提升百分比
// 使用公式 (oldCost/newCost - 1) * 100，当任一值 <= 0 时返回 0
func improvementPercent(oldCost, newCost float64) float64 {
	if oldCost <= 0 || newCost <= 0 {
		return 0
	}
	return (oldCost/newCost - 1) * 100
}

// ==================== 辅助函数 ====================

// buildIndexSuggestion 构建索引建议
func buildIndexSuggestion(ctx *AdvisorContext, tableNameO string,
	candidate *candidateIndex, relatedIssue *Issue) *Suggestion {

	if candidate == nil || len(candidate.columnNames) == 0 {
		return nil
	}

	lang := ctx.Language
	indexName := generateIndexName(tableNameO, candidate.columnNames)
	actionSQL := fmt.Sprintf("CREATE INDEX %s ON %s (%s)",
		indexName, tableNameO, candidate.joinCols)

	// 构建理由
	var reason string
	switch candidate.candidateType {
	case "ESR":
		reason = locale.Localize(lang, OptESRSelectedReason, nil)
	case "ERS":
		reason = locale.Localize(lang, OptERSSelectedReason, nil)
	default:
		reason = locale.Localize(lang, OptSugSimpleIndexReason, nil)
	}

	// 覆盖索引列说明
	if len(candidate.coveringCols) > 0 {
		reason += "; " + locale.Localize(lang, OptSugCoveringColsReason, map[string]interface{}{
			"Columns": strings.Join(candidate.coveringCols, ", "),
		})
	}

	// 风险检查
	risk := ""
	tableNameL := strings.ToLower(tableNameO)
	tableInfo := ctx.GetTableInfo(tableNameL)
	if tableInfo != nil && len(tableInfo.Indexes) >= ctx.Config.MaxIndexesPerTable {
		risk = locale.Localize(lang, OptSugTooManyIndexesRisk, map[string]interface{}{
			"Count": len(tableInfo.Indexes),
		})
	}

	issueID := ""
	if relatedIssue != nil {
		issueID = relatedIssue.ID
	}

	basis := ""
	if tableInfo != nil {
		basis = buildIndexBasis(tableInfo, candidate.columnNames)
	}

	sug := &Suggestion{
		ID:      nextSuggestionID(),
		IssueID: issueID,
		Table:   tableNameO,
		Message: locale.Localize(lang, OptSugCreateIndexMessage, nil),
		Basis:   basis,
		Actions: []*SugAction{{
			Type: SugCreateIndex,
			SQL:  actionSQL,
			Message: locale.Localize(lang, OptSugCreateIndexActionMessage, map[string]interface{}{
				"IndexName": indexName, "Table": tableNameO,
			}),
		}},
		Reason:       reason,
		Risk:         risk,
		Priority:     8,
		IndexColumns: candidate.columnNames,
	}

	// 附加代价对比
	if ctx.CurrentCost != nil && candidate.QueryCost != nil {
		currentCost := ctx.CurrentCost.TotalCost
		newCost := candidate.QueryCost.TotalCost
		improvement := improvementPercent(currentCost, newCost)
		reduced := rowsReduced(ctx.CurrentCost, candidate.QueryCost)
		before := costSnapshotFromQueryCost(ctx.CurrentCost)
		after := costSnapshotFromQueryCost(candidate.QueryCost)

		// 低效建议：improvement 不足且无本质改善，标记为低优先级并附加说明
		isLowImprovement := improvement < ctx.Config.MinImprovementPercent &&
			!hasQualitativeImprovement(before, after, reduced, ctx.Config.MinRowsReducedPercent)
		if isLowImprovement {
			markLowImprovementSuggestion(sug, lang, before, after, improvement, reduced, ctx.Config)
		}

		sug.Cost = &CostComparison{
			Before:      *before,
			After:       *after,
			Improvement: improvement,
			RowsReduced: reduced,
		}

		if improvement >= 100 {
			sug.Priority = 10
		}
	}

	return sug
}

// columnsEqual 比较两个列名切片是否相同
func columnsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

// getColumnSelectivity 获取列的区分度
// @TODO 改正成选择性 1/NDV
func getColumnSelectivity(tableInfo *db.TableInfo, colNameL string) float64 {
	if tableInfo == nil {
		return 0
	}

	stats := tableInfo.GetColumnStats(colNameL)
	if stats == nil || tableInfo.GetTableRows() == 0 {
		return 0
	}

	sel := float64(stats.GetDistinctCount()) / float64(tableInfo.GetTableRows())
	return math.Max(1, sel)
}
