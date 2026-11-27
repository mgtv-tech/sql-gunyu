package optimizer

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// indexColumn 候选索引列
type indexColumn struct {
	name        string
	selectivity float64
	colType     string // eq, range, order, group, select, pushdown
	condCode    explain.OpConditionCode
}

// classifiedColumns 从 conjuncts 中分类出的列
type classifiedColumns struct {
	eqCols     []indexColumn // 等值列，按选择性降序
	inCols     []indexColumn // IN 列，按选择性降序（MySQL 视为多个单点等值范围，不截断 key part 链）
	rangeCols  []indexColumn // 范围列，按选择性降序
	sortCols   []indexColumn // ORDER BY 列，保持原序
	groupCols  []indexColumn // GROUP BY 列，保持原序
	selectCols []indexColumn // SELECT 列（排除已在上述分类中的列）

	// @TODO: JOIN 列，暂时建议两个索引，一个针对join列，一个针对条件列。
	// 我认为对于驱动表，join列没有任何意义，反而截断了后面的range列。
	// 对于被驱动表，（等值，join）还是（join，等值）理论上是一样的，取决于哪个列的基数更高。
	// 所以都创建索引，让优化器决定谁是驱动表和被驱动表，避免由于索引缺失固定了路径。
	// joinCols   []indexColumn // JOIN 列，保持原序。
}

// classifyColumnsFromConjunct groups structurally indexable columns by access role.
// Unsupported types are rejected; distinctness remains a cost/ordering input.
func classifyColumnsFromConjunct(conjunct *explain.Conjunct, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, tableNameL string, lang string, catalog *sqli18n.Catalog, config *OptimizationConfig) (*classifiedColumns, []*Issue) {

	cc := &classifiedColumns{}
	var warnings []*Issue
	seen := make(map[string]explain.OpConditionCode)

	// 从 conjuncts 收集等值和范围条件列
	if conjunct.OpConditions == nil {
		return cc, warnings
	}

	for _, op := range conjunct.OpConditions.Data() {
		if op.RealTableL != "" && !strings.EqualFold(op.RealTableL, tableNameL) {
			continue
		}
		colNameL := op.ColumnL
		code, ok := seen[colNameL]
		if op.Pushdown || (ok && code <= op.Code) {
			continue
		}

		// 列类型校验
		dataType := getColumnDataType(tableInfo, colNameL)
		if isUnsupportedIndexColumnType(dataType) {
			unsupportedArgs := map[string]any{
				"Table": pt.GetRealNameO(), "Column": op.ColumnL, "DataType": dataType,
			}
			warnings = append(warnings, &Issue{
				ID:         nextIssueID("OPT"),
				Source:     SourceExplain,
				Category:   IssueCategoryIndex,
				Type:       IssueNotSuitableForIndex,
				Severity:   analysis.SeverityInfo,
				Clause:     "WHERE",
				Table:      pt.GetRealNameO(),
				Columns:    []string{op.ColumnL},
				ExprSQL:    op.ColumnL,
				Message:    sqli18n.LocalizeWithCatalog(catalog, lang, OptUnsupportedColTypeMessage, unsupportedArgs),
				MessageRef: NewMessageRef(OptUnsupportedColTypeMessage, unsupportedArgs),
			})
			continue
		}

		// Distinctness informs ordering and cost, never structural admission.
		selectivity := getColumnSelectivity(tableInfo, colNameL)

		seen[colNameL] = op.Code
		switch op.Code {
		case explain.OpConditionCodeEq:
			cc.eqCols = append(cc.eqCols, indexColumn{
				name: op.ColumnL, selectivity: selectivity, colType: "eq", condCode: op.Code,
			})
		case explain.OpConditionCodeIn:
			colType := "in"
			if isSubqueryMembership(op) {
				colType = "subquery_in"
			}
			cc.inCols = append(cc.inCols, indexColumn{
				name: op.ColumnL, selectivity: selectivity, colType: colType, condCode: op.Code,
			})
		case explain.OpConditionCodeRange:
			cc.rangeCols = append(cc.rangeCols, indexColumn{
				name: op.ColumnL, selectivity: selectivity, colType: "range", condCode: op.Code,
			})
		case explain.OpConditionCodeLike:
			cc.rangeCols = append(cc.rangeCols, indexColumn{
				name: op.ColumnL, selectivity: selectivity, colType: "range", condCode: op.Code,
			})
		}
	}

	// 等值列按选择性降序排序
	sort.Slice(cc.eqCols, func(i, j int) bool {
		if cc.eqCols[i].selectivity == cc.eqCols[j].selectivity {
			return cc.eqCols[i].name < cc.eqCols[j].name
		}
		return cc.eqCols[i].selectivity > cc.eqCols[j].selectivity
	})

	// IN 列按选择性降序排序
	sort.Slice(cc.inCols, func(i, j int) bool {
		if cc.inCols[i].selectivity == cc.inCols[j].selectivity {
			return cc.inCols[i].name < cc.inCols[j].name
		}
		return cc.inCols[i].selectivity > cc.inCols[j].selectivity
	})

	// 范围列按选择性降序排序
	sort.SliceStable(cc.rangeCols, func(i, j int) bool {
		if cc.rangeCols[i].selectivity != cc.rangeCols[j].selectivity {
			return cc.rangeCols[i].selectivity > cc.rangeCols[j].selectivity
		}
		return strings.ToLower(cc.rangeCols[i].name) < strings.ToLower(cc.rangeCols[j].name)
	})

	// 收集 ORDER BY 列
	if pt.OrderFields != nil {
		for _, f := range pt.OrderFields.All() {
			if f.Column == nil {
				continue
			}
			tbl := f.Table()
			if tbl != "" && !strings.EqualFold(tbl, tableNameL) {
				continue
			}
			colName := f.Name()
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
			tbl := f.Table()
			if tbl != "" && !strings.EqualFold(tbl, tableNameL) {
				continue
			}
			colName := f.Name()
			cc.groupCols = append(cc.groupCols, indexColumn{
				name: colName, colType: "group",
			})
		}
	}

	// 收集 SELECT 列（排除已在 eq/range/sort/group 中的列）
	collectSelectCols(cc, pt, tableInfo, seen)

	return cc, warnings
}

func isSubqueryMembership(condition *explain.OpCondition) bool {
	if condition == nil {
		return false
	}
	membership, ok := condition.Expr.(*parser.PatternInExpr)
	return ok && membership.Sel != nil
}

func conjunctHasSubqueryMembership(conjunct *explain.Conjunct) bool {
	if conjunct == nil || conjunct.OpConditions == nil {
		return false
	}
	for _, condition := range conjunct.OpConditions.Data() {
		if isSubqueryMembership(condition) {
			return true
		}
	}
	return false
}

// isColumnToColumnComparison identifies join and correlated-subquery predicates.
// Their value comes from repeated lookups, so NDV alone must not discard the
// candidate before the whole-query cost model evaluates it.
func isColumnToColumnComparison(condition *explain.OpCondition) bool {
	if condition == nil {
		return false
	}
	binary, ok := condition.Expr.(*parser.BinaryOperationExpr)
	if !ok {
		return false
	}
	_, _, leftColumn := parser.ExtractColumnSchemaTableNameL(binary.L)
	_, _, rightColumn := parser.ExtractColumnSchemaTableNameL(binary.R)
	return leftColumn != "" && rightColumn != ""
}

// collectSelectCols 收集 SELECT 列（排除已在 eq/range/sort/group 中的列）
func collectSelectCols(cc *classifiedColumns, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, seen map[string]explain.OpConditionCode) {
	if pt.ProjectedColumns == nil || pt.HasWildcardProjection {
		return
	}
	for _, colNameL := range pt.ProjectedColumns.Items() {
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

// getCoveringColumns 获取原始 SELECT 投影依赖中尚未包含的列，使索引成为覆盖索引。
// InnoDB 二级索引叶子节点隐式包含主键列，因此跳过 PK 列以节省索引列名额
func getCoveringColumns(cols []string, table *explain.VirtualTable, info *db.TableInfo, maxCols int) []string {
	if table == nil || !table.CoveringIndexEligible || table.HasWildcardProjection || table.ProjectedColumns == nil {
		return nil
	}
	seen := collections.NewSet[string]()
	for _, col := range cols {
		seen.Add(strings.ToLower(col))
	}
	unseen := []string{}
	for _, val := range table.ProjectedColumns.Items() {
		// PK 列已隐式包含在二级索引中，无需显式追加
		if table.PKColumns != nil && table.PKColumns.Contains(val) {
			continue
		}
		if !seen.Contains(val) {
			// A prefix of TEXT/BLOB does not cover the original value.
			if isUnsupportedIndexColumnType(getColumnDataType(info, val)) {
				return nil
			}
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

// isPKColumn 检查列名是否为主键列
func isPKColumn(table *explain.VirtualTable, colName string) bool {
	if table == nil || table.PKColumns == nil || table.PKColumns.Len() == 0 {
		return false
	}
	return table.PKColumns.Contains(strings.ToLower(colName))
}

// allColumnsPK 检查分类后的条件列是否全部为 PK 列
// 当所有 eq/in/range 列都是 PK 列时，聚簇索引已经最优，无需生成二级索引候选
func allColumnsPK(table *explain.VirtualTable, cc *classifiedColumns) bool {
	if table == nil || table.PKColumns == nil || table.PKColumns.Len() == 0 {
		return false
	}
	for _, c := range cc.eqCols {
		if !isPKColumn(table, c.name) {
			return false
		}
	}
	for _, c := range cc.inCols {
		if !isPKColumn(table, c.name) {
			return false
		}
	}
	for _, c := range cc.rangeCols {
		if !isPKColumn(table, c.name) {
			return false
		}
	}
	return true
}

// generateESRCandidate ESR: [等值列] + [排序列] + [范围列]
func generateESRCandidate(table *explain.VirtualTable, cc *classifiedColumns, info *db.TableInfo, config *OptimizationConfig, supportsDescIdx bool, tableRows int64) ([]string, []string) {
	cols := generateESRCandidateWithoutRecovering(table, cc, config, supportsDescIdx, tableRows)

	// 尝试追加覆盖索引列
	maxCols := 10
	if config != nil && config.MaxIndexColumns > 0 {
		maxCols = config.MaxIndexColumns
	}
	return cols, getCoveringColumns(cols, table, info, maxCols)
}

// generateESRCandidateWithoutRecovering EISR: [等值列] + [IN列] + [排序列] + [范围列]
// IN 列放在等值列之后，MySQL 将 IN 视为多个单点等值范围，不截断 key part 链
// 排序列后面仍然加上范围列，是为了索引scan的时候能够进行过滤
func generateESRCandidateWithoutRecovering(table *explain.VirtualTable, cc *classifiedColumns, config *OptimizationConfig, supportsDescIdx bool, tableRows int64) []string {
	var cols []string
	seen := make(map[string]bool)

	// 等值列（跳过 PK 列：InnoDB 二级索引隐式包含 PK，显式添加浪费列名额）
	for _, c := range cc.eqCols {
		nameL := strings.ToLower(c.name)
		if !seen[nameL] && !isPKColumn(table, c.name) {
			cols = append(cols, c.name)
			seen[nameL] = true
		}
	}

	// IN 列（跳过 PK 列）
	for _, c := range cc.inCols {
		nameL := strings.ToLower(c.name)
		if !seen[nameL] && !isPKColumn(table, c.name) {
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
		// InnoDB 二级索引 B+Tree key 为 (index_cols, pk_cols)，PK 列已隐式包含：
		// - 有 eq/in 前缀时：相同 key 值内按 PK 排序，ORDER BY pk 隐式满足
		// - 无 eq/in 前缀时：显式添加 PK sort 列与聚簇索引冗余
		if isPKColumn(table, c.name) {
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

	// 范围列（最多1个，跳过 PK 列）：选择估算过滤成本最低的范围列
	if best, ok := selectBestRangeColumn(cc.rangeCols, seen, tableRows); ok {
		if !isPKColumn(table, best.name) {
			cols = append(cols, best.name)
			seen[strings.ToLower(best.name)] = true
		}
	}
	return cols
}

// generateERSCandidate ERS: [等值列] + [范围列(最多1个)] + [排序列]
func generateERSCandidate(table *explain.VirtualTable, cc *classifiedColumns, info *db.TableInfo, config *OptimizationConfig, supportsDescIdx bool, tableRows int64) ([]string, []string) {
	cols := generateERSCandidateWithoutRecovering(table, cc, config, supportsDescIdx, tableRows)

	// 尝试追加覆盖索引列
	maxCols := 10
	if config != nil && config.MaxIndexColumns > 0 {
		maxCols = config.MaxIndexColumns
	}
	return cols, getCoveringColumns(cols, table, info, maxCols)
}

// generateERSCandidateWithoutRecovering EIRS: [等值列] + [IN列] + [范围访问首列] + [其余范围过滤列] + [排序列]
func generateERSCandidateWithoutRecovering(table *explain.VirtualTable, cc *classifiedColumns, config *OptimizationConfig, supportsDescIdx bool, tableRows int64) []string {
	var cols []string
	seen := make(map[string]bool)
	maxCols := 10
	if config != nil && config.MaxIndexColumns > 0 {
		maxCols = config.MaxIndexColumns
	}

	// 等值列（跳过 PK 列：InnoDB 二级索引隐式包含 PK，显式添加浪费列名额）
	for _, c := range cc.eqCols {
		nameL := strings.ToLower(c.name)
		if !seen[nameL] && !isPKColumn(table, c.name) {
			cols = append(cols, c.name)
			seen[nameL] = true
		}
	}

	// IN 列（跳过 PK 列）
	for _, c := range cc.inCols {
		nameL := strings.ToLower(c.name)
		if !seen[nameL] && !isPKColumn(table, c.name) {
			cols = append(cols, c.name)
			seen[nameL] = true
		}
	}

	// 选择一个范围访问首列；其余范围列随后作为过滤/覆盖列追加。
	if best, ok := selectBestRangeColumn(cc.rangeCols, seen, tableRows); ok {
		if !isPKColumn(table, best.name) {
			cols = append(cols, best.name)
			seen[strings.ToLower(best.name)] = true
		}
	}
	// Once a range column leads the index, trailing GROUP BY/ORDER BY columns
	// cannot provide a global order across the scanned range. Keep the other
	// range predicates ahead of grouping columns so MySQL can still evaluate
	// them from the covering index (and use ICP where supported).
	for _, candidate := range cc.rangeCols {
		nameL := strings.ToLower(candidate.name)
		if len(cols) >= maxCols || seen[nameL] || isPKColumn(table, candidate.name) {
			continue
		}
		cols = append(cols, candidate.name)
		seen[nameL] = true
	}

	// 排序/分组列
	sortCols := cc.sortCols
	if len(sortCols) == 0 {
		sortCols = cc.groupCols
	}
	for i, c := range sortCols {
		if len(cols) >= maxCols {
			break
		}
		nameL := strings.ToLower(c.name)
		if seen[nameL] {
			continue
		}
		// InnoDB 二级索引 B+Tree key 为 (index_cols, pk_cols)，PK 列已隐式包含：
		// - 有 eq/in 前缀时：相同 key 值内按 PK 排序，ORDER BY pk 隐式满足
		// - 无 eq/in 前缀时：显式添加 PK sort 列与聚簇索引冗余
		if isPKColumn(table, c.name) {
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

// handleOptimizationScenario returns diagnoses and independent, screened designs.
func handleOptimizationScenario(ctx *AdvisorContext, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, allCNFs []*explain.Conjunct, existingIndexes []*db.VirtualIndex) indexExplorationResult {

	if len(allCNFs) == 0 || tableInfo == nil {
		return indexExplorationResult{}
	}

	// 前置检查：扫描行数太少，跳过。扫描规模使用 Agent 级诊断策略。
	// A small scan can be repeated many times by a join or subquery. Its
	// eligibility must be decided using whole-query work, not one probe.
	repeatedLookup := pt.QueryBlockID > 1 || (pt.JoinLookupFields != nil && pt.JoinLookupFields.Len() > 0)
	if !repeatedLookup && pt.TableAccess != nil && pt.TableAccess.RowsExaminedPerScan < diagnosticThresholds(ctx.AnalyzeContext).LargeScanRows {
		threshold := diagnosticThresholds(ctx.AnalyzeContext).LargeScanRows
		reason := CandidateReason{
			Code: "SCAN_BELOW_ROWS_THRESHOLD", Stage: "ELIGIBILITY",
			Disposition: CandidateDispositionNoOpportunity, Rule: "table_index", Clause: "PLAN",
			ObservedValue: fmt.Sprintf("%d rows", pt.TableAccess.RowsExaminedPerScan),
			Threshold:     fmt.Sprintf("%d rows", threshold),
		}
		setCandidateReasonMessage(ctx.AnalyzeContext, &reason, OptCandidateScanBelowThreshold, map[string]any{
			"Rows": pt.TableAccess.RowsExaminedPerScan, "Threshold": threshold,
		})
		recordCandidateReason(ctx.AnalyzeContext, pt, reason)
		return indexExplorationResult{}
	}

	// 生成候选索引（快速代价估算 + 去重 + 剪枝 + 贪心集合覆盖）
	candidates, warnings := candidateIndexesForConjuncts(ctx, pt, tableInfo, allCNFs, existingIndexes)
	if len(candidates) == 0 {
		return indexExplorationResult{Issues: warnings}
	}

	// Phase 1: 快速筛选 — 用 FastEstimate 淘汰明显无价值的候选
	var passed []*candidateIndex
	for _, c := range candidates {
		if quickValidateCandidate(ctx, c, allCNFs, existingIndexes, pt, tableInfo) {
			passed = append(passed, c)
		}
	}
	if len(passed) == 0 {
		return indexExplorationResult{Issues: warnings}
	}

	// Existing access coverage is not a missing-index diagnosis. Keep optional
	// designs outside RuleResult.Issues while retaining their evaluation inputs.
	opportunity := newIndexOpportunity(pt)
	for _, candidate := range passed {
		suggestion := buildIndexSuggestion(ctx, pt.GetRealNameO(), candidate, "", tableInfo)
		if suggestion != nil {
			suggestion.ID = analysis.SemanticID("suggestion", opportunity.ID, opportunitySuggestionKey(suggestion))
			opportunity.Suggestions = append(opportunity.Suggestions, suggestion)
		}
	}
	if len(opportunity.Suggestions) > 0 {
		return indexExplorationResult{Issues: warnings, Opportunities: []*OptimizationOpportunity{opportunity}}
	}
	return indexExplorationResult{Issues: warnings}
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
	inCols := make(map[string]bool)
	subqueryCols := make(map[string]bool)
	rangeCols := make(map[string]bool)
	if conj != nil && conj.OpConditions != nil {
		for _, op := range conj.OpConditions.Data() {
			if op.RealTableL != "" && !strings.EqualFold(op.RealTableL, tableNameL) {
				continue
			}
			colL := strings.ToLower(op.ColumnL)
			switch op.Code {
			case explain.OpConditionCodeEq:
				eqCols[colL] = true
			case explain.OpConditionCodeIn:
				inCols[colL] = true
				subqueryCols[colL] = isSubqueryMembership(op)
			case explain.OpConditionCodeRange:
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
		case subqueryCols[colL]:
			colType = cost.CandidateIndexColumnTypeSubqueryIn
		case inCols[colL]:
			colType = cost.CandidateIndexColumnTypeIn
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

	// 检查候选索引是否与现有全宽升序 B-tree 索引完全重复
	candidateColsL := toLowerSlice(c.columnNames)
	if existingIndex := existingCoveringIndex(existingIndexes, candidateColsL); existingIndex != "" {
		reason := CandidateReason{
			Code: "EXISTING_INDEX_COVERS", Stage: "FAST_VALIDATION",
			Disposition: CandidateDispositionNoOpportunity, Rule: "table_index", Clause: "WHERE",
			Columns: append([]string(nil), candidateColsL...), ExistingIndex: existingIndex,
			NextAction: "KEEP_EXISTING_INDEX",
		}
		setCandidateReasonMessage(ctx.AnalyzeContext, &reason, OptCandidateExistingIndexCovers, map[string]any{
			"Table": pt.GetRealNameO(), "Columns": strings.Join(candidateColsL, ", "),
		})
		recordCandidateReason(ctx.AnalyzeContext, pt, reason)
		return false
	}

	if c.deferCost || c.candidateType == "PATTERN" {
		return true
	}

	// Local IN-list heuristics cannot prove that a subquery-driven access is
	// cheaper. Keep nonduplicate candidates for the whole-query evaluator.
	for _, index := range c.sourceCNFIdxs {
		if index >= 0 && index < len(cnfs) && conjunctHasSubqueryMembership(cnfs[index]) {
			return true
		}
	}

	// Reject only when every covered conjunct has a sufficiently cheap existing path.
	// 只要有任何一个 CNF 没有现有索引覆盖或候选对其有显著改善，候选就通过。
	costCtx := buildCostContext(ctx)
	allCNFsCoveredWell := true
	bestImprovement := math.Inf(-1)
	bestExistingIndex := ""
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
				bestExistingIndex = idx.Name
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
			if improvement > bestImprovement {
				bestImprovement = improvement
			}
			if improvement >= ctx.OptimizationConfig.MinImprovementPercent {
				allCNFsCoveredWell = false
				break
			}
		}
	}
	if allCNFsCoveredWell {
		if math.IsInf(bestImprovement, -1) {
			bestImprovement = 0
		}
		threshold := ctx.OptimizationConfig.MinImprovementPercent
		reason := CandidateReason{
			Code: "EXISTING_INDEX_COST_EFFECTIVE", Stage: "FAST_VALIDATION",
			Disposition: CandidateDispositionNoOpportunity, Rule: "table_index", Clause: "WHERE",
			Columns: append([]string(nil), candidateColsL...), ExistingIndex: bestExistingIndex,
			ObservedValue: fmt.Sprintf("%.6g%% modeled fast-cost change", bestImprovement),
			Threshold:     fmt.Sprintf("%.6g%% minimum improvement", threshold),
			NextAction:    "KEEP_EXISTING_INDEX",
		}
		setCandidateReasonMessage(ctx.AnalyzeContext, &reason, OptCandidateExistingIndexCostEffective, map[string]any{
			"Table": pt.GetRealNameO(), "Columns": strings.Join(candidateColsL, ", "),
			"ImprovementPercent": formatWhatIfPercent(bestImprovement),
			"ThresholdPercent":   formatWhatIfPercent(threshold),
		})
		recordCandidateReason(ctx.AnalyzeContext, pt, reason)
	}

	return !allCNFsCoveredWell
}

// ==================== 场景 3: 索引提示 ====================

// evaluateCostWithIndexes 用指定的索引集合评估查询代价
func evaluateCostWithIndexes(ctx *AdvisorContext, indexes []*db.VirtualIndex,
	pt *explain.VirtualTable, tableInfo *db.TableInfo,
	priorVirtual bool) *cost.QueryCost {

	tim := &cost.TableInfoMap{TableInfos: ctx.EnsureTableInfos()}
	return cost.EstimateBestAccessPathCost(ctx.DBCtx, indexes, pt, *tim,
		&cost.AccessPathOptions{RequireIndex: priorVirtual})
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
	newCandidate *candidateIndex, tableInfo *db.TableInfo) []*Issue {

	tableNameO := pt.GetRealNameO()
	indexNames := strings.Join(hint.IndexNames, ", ")

	minImprovement := 5.0
	if ctx.OptimizationConfig != nil {
		minImprovement = ctx.OptimizationConfig.MinImprovementPercent
	}

	if hint.HintType == parser.IndexHintForce {
		return makeForceIndexDecision(ctx, pt, hint, costWithHint, costWithoutHint,
			costWithNewIndex, newCandidate, tableNameO, indexNames, minImprovement, tableInfo)
	}

	if hint.HintType == parser.IndexHintIgnore {
		return makeIgnoreIndexDecision(ctx, pt, hint, costWithHint, costWithoutHint,
			costWithNewIndex, newCandidate, tableNameO, indexNames, minImprovement, tableInfo)
	}

	return nil
}

// makeForceIndexDecision FORCE INDEX 决策逻辑
func makeForceIndexDecision(ctx *AdvisorContext, pt *explain.VirtualTable,
	hint *indexHintInfo,
	costWithHint, costWithoutHint, costWithNewIndex *cost.QueryCost,
	newCandidate *candidateIndex,
	tableNameO, indexNames string, minImprovement float64, tableInfo *db.TableInfo) []*Issue {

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
				Severity: analysis.SeverityWarning,
				Clause:   "INDEX_HINT",
				Table:    tableNameO,
			}
			sug := buildIndexSuggestion(ctx, tableNameO, newCandidate, issue.ID, tableInfo)
			if sug != nil {
				messageArgs := map[string]interface{}{"Indexes": indexNames}
				removeAction := &SugAction{
					Type:       SugRemoveForce,
					Message:    ctx.Localize(OptSugRemoveForceActionMessage, nil),
					MessageRef: NewMessageRef(OptSugRemoveForceActionMessage, nil),
				}
				sug.Actions = append([]*SugAction{removeAction}, sug.Actions...)
				sug.HintChanges = []SuggestionHintChange{hintRemovalChange(hint)}
				sug.Message = ctx.Localize(OptHintRemoveForceNewIndexMessage, messageArgs)
				sug.MessageRef = NewMessageRef(OptHintRemoveForceNewIndexMessage, messageArgs)
				issue.Message = sug.Message
				issue.MessageRef = sug.MessageRef
				issue.Detail = sug.Reason
				issue.Suggestions = append(issue.Suggestions, sug)
				return []*Issue{issue}
			}
		}
	}

	// 检查去掉 FORCE 后是否显著更好
	if isSignificantlyBetter(costWithoutHint, costWithHint, minImprovement) {
		messageArgs := map[string]any{"Indexes": indexNames}
		message, messageRef := localized(ctx.AnalyzeContext, OptHintRemoveForceLetOptimizerMessage, messageArgs)
		actionMessage, actionMessageRef := localized(ctx.AnalyzeContext, OptSugRemoveForceActionMessage, nil)
		reason, reasonRef := localized(ctx.AnalyzeContext, OptSugRemoveForceReason, messageArgs)
		risk, riskRef := localized(ctx.AnalyzeContext, OptSugRemoveForceRisk, nil)
		sug := &Suggestion{
			ID:         nextSuggestionID(),
			Table:      tableNameO,
			Message:    message,
			MessageRef: messageRef,
			Actions: []*SugAction{{
				Type:       SugRemoveForce,
				Message:    actionMessage,
				MessageRef: actionMessageRef,
			}},
			Reason:      reason,
			ReasonRefs:  []*MessageRef{reasonRef},
			Risk:        risk,
			RiskRef:     riskRef,
			Priority:    7,
			HintChanges: []SuggestionHintChange{hintRemovalChange(hint)},
		}
		issue := buildIssueWithSuggestion(IssueBadForceIndex, analysis.SeverityWarning, tableNameO, sug.Message, sug.Reason, sug)
		return []*Issue{issue}
	}

	// FORCE 有效或无显著差异 → 保持
	keepForceArgs := map[string]any{"Indexes": indexNames}
	keepForceMessage, keepForceMessageRef := localized(ctx.AnalyzeContext, OptHintKeepForceMessage, keepForceArgs)
	sug := &Suggestion{
		ID:         nextSuggestionID(),
		Table:      tableNameO,
		Message:    keepForceMessage,
		MessageRef: keepForceMessageRef,
		Priority:   3,
	}
	issue := buildIssueWithSuggestion(IssueBadForceIndex, analysis.SeverityNotice, tableNameO, sug.Message, sug.Reason, sug)
	return []*Issue{issue}
}

// makeIgnoreIndexDecision IGNORE INDEX 决策逻辑
func makeIgnoreIndexDecision(ctx *AdvisorContext, pt *explain.VirtualTable,
	hint *indexHintInfo,
	costWithHint, costWithoutHint, costWithNewIndex *cost.QueryCost,
	newCandidate *candidateIndex,
	tableNameO, indexNames string, minImprovement float64, tableInfo *db.TableInfo) []*Issue {

	// 检查去掉 IGNORE 后是否显著更好（被忽略的索引其实有用）
	if isSignificantlyBetter(costWithoutHint, costWithHint, minImprovement) {
		messageArgs := map[string]any{"Indexes": indexNames}
		message, messageRef := localized(ctx.AnalyzeContext, OptHintRemoveIgnoreMessage, messageArgs)
		actionMessage, actionMessageRef := localized(ctx.AnalyzeContext, OptSugRemoveIgnoreActionMessage, nil)
		reason, reasonRef := localized(ctx.AnalyzeContext, OptSugRemoveIgnoreReason, messageArgs)
		sug := &Suggestion{
			ID:         nextSuggestionID(),
			Table:      tableNameO,
			Message:    message,
			MessageRef: messageRef,
			Actions: []*SugAction{{
				Type:       SugRemoveIgnore,
				Message:    actionMessage,
				MessageRef: actionMessageRef,
			}},
			Reason:      reason,
			ReasonRefs:  []*MessageRef{reasonRef},
			Priority:    6,
			HintChanges: []SuggestionHintChange{hintRemovalChange(hint)},
		}
		issue := buildIssueWithSuggestion(IssueBadIgnoreIndex, analysis.SeverityWarning, tableNameO, sug.Message, sug.Reason, sug)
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
			Severity: analysis.SeverityWarning,
			Clause:   "INDEX_HINT",
			Table:    tableNameO,
		}
		sug := buildIndexSuggestion(ctx, tableNameO, newCandidate, issue.ID, tableInfo)
		if sug != nil {
			messageArgs := map[string]interface{}{"Indexes": indexNames}
			sug.Message = ctx.Localize(OptHintKeepIgnoreNewIndexMessage, messageArgs)
			sug.MessageRef = NewMessageRef(OptHintKeepIgnoreNewIndexMessage, messageArgs)
			issue.Message = sug.Message
			issue.MessageRef = sug.MessageRef
			issue.Detail = sug.Reason
			issue.Suggestions = append(issue.Suggestions, sug)
			return []*Issue{issue}
		}
	}

	// IGNORE 合理 → 保持
	keepIgnoreArgs := map[string]any{"Indexes": indexNames}
	keepIgnoreMessage, keepIgnoreMessageRef := localized(ctx.AnalyzeContext, OptHintKeepIgnoreMessage, keepIgnoreArgs)
	sug := &Suggestion{
		ID:         nextSuggestionID(),
		Table:      tableNameO,
		Message:    keepIgnoreMessage,
		MessageRef: keepIgnoreMessageRef,
		Priority:   3,
	}
	issue := buildIssueWithSuggestion(IssueBadIgnoreIndex, analysis.SeverityNotice, tableNameO, sug.Message, sug.Reason, sug)
	return []*Issue{issue}
}

func hintRemovalChange(hint *indexHintInfo) SuggestionHintChange {
	if hint == nil {
		return SuggestionHintChange{}
	}
	return SuggestionHintChange{
		HintID: hint.HintID, Operation: HintChangeRemove,
		Table: hint.TableNameO, HintType: hintTypeName(hint.HintType),
		HintScope: hintScopeName(hint.HintScope), IndexNames: append([]string(nil), hint.IndexNames...),
	}
}

func hintTypeName(hintType parser.IndexHintType) string {
	switch hintType {
	case parser.IndexHintUse:
		return "USE"
	case parser.IndexHintIgnore:
		return "IGNORE"
	case parser.IndexHintForce:
		return "FORCE"
	case parser.IndexHintOrderIndex:
		return "ORDER_INDEX"
	case parser.IndexHintNoOrderIndex:
		return "NO_ORDER_INDEX"
	default:
		return "UNKNOWN"
	}
}

func hintScopeName(scope parser.IndexHintScope) string {
	switch scope {
	case parser.IndexHintForJoin:
		return "JOIN"
	case parser.IndexHintForOrderBy:
		return "ORDER_BY"
	case parser.IndexHintForGroupBy:
		return "GROUP_BY"
	default:
		return "ALL"
	}
}

func buildIssueWithSuggestion(issueType IssueType, severity analysis.Severity, table, message, detail string, sug *Suggestion) *Issue {
	issue := &Issue{
		ID:       nextIssueID("OPT"),
		Source:   SourceExplain,
		Category: IssueCategoryIndex,
		Type:     issueType,
		Severity: severity,
		Clause:   "INDEX_HINT",
		Table:    table,
		Message:  message,
		Detail:   detail,
	}
	if sug != nil {
		sug.IssueID = issue.ID
		if sug.Table == "" {
			sug.Table = table
		}
		issue.MessageRef = sug.MessageRef
		if len(sug.ReasonRefs) == 1 {
			issue.DetailRef = sug.ReasonRefs[0]
		}
		issue.Suggestions = append(issue.Suggestions, sug)
	}
	return issue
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

// buildIndexSuggestion constructs a physical design independently of a diagnosis.
func buildIndexSuggestion(ctx *AdvisorContext, tableNameO string,
	candidate *candidateIndex, issueID string,
	tableInfo *db.TableInfo) *Suggestion {

	if candidate == nil || len(candidate.columnNames) == 0 {
		return nil
	}
	indexCols := sanitizeIndexColumns(candidate.columnNames)
	if len(indexCols) == 0 {
		return nil
	}
	if !indexColumnsExist(tableInfo, indexCols) {
		return nil
	}
	for _, column := range indexCols {
		if isUnsupportedIndexColumnType(getColumnDataType(tableInfo, column)) {
			return nil
		}
	}

	key, ok := ctx.relationKeyForTableInfo(tableInfo)
	if !ok {
		key, ok = ctx.relationKeyForName("", tableNameO)
	}
	if !ok {
		return nil
	}
	identity := ctx.relationIdentity(key)
	if tableInfo == nil {
		tableInfo = ctx.TableInfo(key)
	}
	indexName := generateUniqueIndexName(identity.DisplayTable, indexCols, tableInfo)
	actionSQL, err := renderCreateIndexSQL(identity, indexName, indexCols)
	if err != nil {
		return nil
	}

	// 构建理由
	var reason string
	var reasonRefs []*MessageRef
	switch candidate.candidateType {
	case "ESR":
		reason = ctx.Localize(OptESRSelectedReason, nil)
		reasonRefs = append(reasonRefs, NewMessageRef(OptESRSelectedReason, nil))
	case "ERS":
		reason = ctx.Localize(OptERSSelectedReason, nil)
		reasonRefs = append(reasonRefs, NewMessageRef(OptERSSelectedReason, nil))
	default:
		reason = ctx.Localize(OptSugSimpleIndexReason, nil)
		reasonRefs = append(reasonRefs, NewMessageRef(OptSugSimpleIndexReason, nil))
	}

	// 覆盖索引列说明
	coveringCols := sanitizeIndexColumns(candidate.coveringCols)
	if len(coveringCols) > 0 {
		coveringArgs := map[string]interface{}{
			"Columns": strings.Join(coveringCols, ", "),
		}
		reason += "; " + ctx.Localize(OptSugCoveringColsReason, coveringArgs)
		reasonRefs = append(reasonRefs, NewMessageRef(OptSugCoveringColsReason, coveringArgs))
	}

	// 风险检查
	risk := ""
	var riskRef *MessageRef
	if tableInfo == nil {
		tableInfo = ctx.TableInfo(key)
	}
	if tableInfo != nil && tableInfo.GetIndexCount() >= ctx.rulePolicy().MaxIndexesPerTable {
		riskArgs := map[string]interface{}{
			"Count": tableInfo.GetIndexCount(),
		}
		risk = ctx.Localize(OptSugTooManyIndexesRisk, riskArgs)
		riskRef = NewMessageRef(OptSugTooManyIndexesRisk, riskArgs)
	}

	basis := ""
	if tableInfo != nil {
		basis = buildIndexBasis(ctx.AnalyzeContext, tableInfo, indexCols)
	}
	messageRef := NewMessageRef(OptSugCreateIndexMessage, nil)
	actionArgs := map[string]interface{}{"IndexName": indexName, "Table": identity.DisplayDatabase + "." + identity.DisplayTable}

	sug := &Suggestion{
		ID:         nextSuggestionID(),
		IssueID:    issueID,
		Database:   identity.DisplayDatabase,
		Table:      identity.DisplayTable,
		Message:    ctx.Localize(OptSugCreateIndexMessage, nil),
		MessageRef: messageRef,
		Basis:      basis,
		BasisRef:   indexEvidenceMessageRef(buildIndexEvidence(tableInfo, indexCols)),
		Actions: []*SugAction{{
			Type:       SugCreateIndex,
			SQL:        actionSQL,
			Message:    ctx.Localize(OptSugCreateIndexActionMessage, actionArgs),
			MessageRef: NewMessageRef(OptSugCreateIndexActionMessage, actionArgs),
		}},
		Reason:       reason,
		ReasonRefs:   reasonRefs,
		Risk:         risk,
		RiskRef:      riskRef,
		Priority:     8,
		IndexColumns: indexCols,
		Index:        newIndexSpec(identity, indexName, indexCols, coveringCols),
		Evidence:     buildIndexEvidence(tableInfo, indexCols),
	}

	return sug
}

func indexColumnsExist(tableInfo *db.TableInfo, columns []string) bool {
	if tableInfo == nil || tableInfo.Meta == nil || len(tableInfo.Meta.Columns) == 0 {
		return true
	}
	for _, column := range columns {
		if tableInfo.GetColumn(strings.ToLower(column)) == nil {
			return false
		}
	}
	return true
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

// estimateRangeFilterSelectivity 根据条件类型和列 NDV 估算范围列的过滤选择率（越小=过滤越好）
// - IN:       min(defaultInListSize / NDV, IN_MAX_FILTER)，IN 条件通常只匹配少量值
// - Range:    COND_FILTER_INEQUALITY (0.3333)，>, <, >=, <=, BETWEEN 的默认估计
// - LikeWild: COND_FILTER_INEQUALITY，前缀通配符 LIKE 无法做前缀扫描，保守估计
func estimateRangeFilterSelectivity(col indexColumn, tableRows int64) float64 {
	const defaultInListSize = 5 // SQL 指纹中 IN 列表的启发式大小

	switch col.condCode {
	case explain.OpConditionCodeIn:
		ndv := int64(0)
		if col.selectivity > 0 && tableRows > 0 {
			// selectivity = NDV / tableRows → NDV = selectivity * tableRows
			ndv = int64(col.selectivity * float64(tableRows))
		}
		if ndv > 1 {
			sel := float64(defaultInListSize) / float64(ndv)
			if sel > cost.IN_MAX_FILTER {
				sel = cost.IN_MAX_FILTER
			}
			return sel
		}
		return cost.COND_FILTER_EQUALITY // NDV 未知时 fallback

	case explain.OpConditionCodeRange:
		return cost.COND_FILTER_INEQUALITY

	case explain.OpConditionCodeLikeWild:
		return cost.COND_FILTER_INEQUALITY

	default:
		return cost.COND_FILTER_INEQUALITY
	}
}

// selectBestRangeColumn 从 rangeCols 中选择估算成本最低的未出现范围列
// 返回选中的 indexColumn 和是否找到；未找到时返回零值和 false
// 这里有个需要注意的地方，如果针对此SQL优化，则要根据range的值来估算哪个列更优；但是如果是针对整个SQL的指纹进行估算，则使用列的选择率；
// 这里选择后者
func selectBestRangeColumn(rangeCols []indexColumn, seen map[string]bool, tableRows int64) (indexColumn, bool) {
	bestSel := 2.0 // 大于任何合法选择率
	var best indexColumn
	found := false
	for _, c := range rangeCols {
		nameL := strings.ToLower(c.name)
		if seen[nameL] {
			continue
		}
		sel := estimateRangeFilterSelectivity(c, tableRows)
		if sel < bestSel {
			bestSel = sel
			best = c
			found = true
		}
	}
	return best, found
}

// getColumnSelectivity returns the distinct-value ratio used to rank persistent
// index designs. Predicate selectivity is estimated separately by the cost
// model because NDV/tableRows cannot describe a specific range threshold.
func getColumnSelectivity(tableInfo *db.TableInfo, colNameL string) float64 {
	if tableInfo == nil {
		return 0
	}

	stats := tableInfo.GetColumnStats(colNameL)
	if stats == nil || tableInfo.GetTableRows() == 0 {
		return 0
	}

	sel := float64(stats.GetDistinctCount()) / float64(tableInfo.GetTableRows())
	return math.Min(1, math.Max(0, sel))
}
