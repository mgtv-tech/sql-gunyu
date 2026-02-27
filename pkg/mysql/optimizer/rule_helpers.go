package optimizer

import (
	"fmt"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
)

// simpleIndexSuggestion 基于 issue 列信息生成简单索引建议
func simpleIndexSuggestion(ctx *AnalyzeContext, tableName string, issue *Issue) []*Suggestion {
	lang := ctx.Language
	indexName := generateIndexName(tableName, issue.Columns)
	actionSQL := fmt.Sprintf("CREATE INDEX %s ON %s (%s)", indexName, tableName, strings.Join(issue.Columns, ", "))
	var basis string
	if ctx != nil {
		tableInfo := ctx.GetTableInfo(strings.ToLower(tableName))
		basis = buildIndexBasis(tableInfo, issue.Columns)
	}

	return []*Suggestion{{
		ID:      nextSuggestionID(),
		IssueID: issue.ID,
		Table:   tableName,
		Message: locale.Localize(lang, OptSugSimpleIndexMessage, map[string]any{
			"Columns": strings.Join(issue.Columns, ", "),
		}),
		Basis: basis,
		Actions: []*SugAction{{
			Type:    SugCreateIndex,
			SQL:     actionSQL,
			Message: locale.Localize(lang, OptSugCreateIndexActionMessage, map[string]any{"IndexName": indexName, "Table": tableName}),
		}},
		Reason:       locale.Localize(lang, OptSugSimpleIndexReason, nil),
		Priority:     calculatePriority(issue),
		IndexColumns: issue.Columns,
	}}
}

func buildIndexBasis(tableInfo *db.TableInfo, cols []string) string {
	if tableInfo == nil || len(cols) == 0 {
		return ""
	}
	rows := tableInfo.GetTableRows()
	if rows <= 0 {
		return ""
	}
	parts := []string{fmt.Sprintf("table_rows=%d", rows)}
	var colParts []string
	for _, col := range cols {
		stats := tableInfo.GetColumnStats(strings.ToLower(col))
		if stats == nil {
			continue
		}
		cardinality := stats.GetDistinctCount()
		selectivity := float64(0)
		if rows > 0 {
			selectivity = float64(cardinality) / float64(rows)
		}
		colParts = append(colParts, fmt.Sprintf("%s(card=%d,sel=%.2f%%)", col, cardinality, selectivity*100))
	}
	if len(colParts) > 0 {
		parts = append(parts, fmt.Sprintf("columns=[%s]", strings.Join(colParts, ", ")))
	}
	return strings.Join(parts, "; ")
}

// suggestSubqueryToJoin IN 子查询改写为 JOIN
func suggestSubqueryToJoin(ctx *AnalyzeContext, issue *Issue) []*Suggestion {
	if len(issue.Columns) == 0 {
		return nil
	}

	lang := ctx.Language
	tableName := issue.Table
	colName := issue.Columns[0]

	// 格式化的注释模板（SugRewriteSQL 类型），不是可直接执行的 SQL。
	actionSQL := fmt.Sprintf(
		"-- Rewrite as JOIN:\n-- SELECT %s.* FROM %s INNER JOIN <subquery_table> ON %s.%s = <subquery_table>.%s WHERE ...\n-- Or rewrite as EXISTS:\n-- SELECT * FROM %s WHERE EXISTS (SELECT 1 FROM <subquery_table> WHERE <subquery_table>.%s = %s.%s AND ...)",
		tableName, tableName, tableName, colName, colName,
		tableName, colName, tableName, colName,
	)

	return []*Suggestion{{
		ID:      nextSuggestionID(),
		IssueID: issue.ID,
		Table:   tableName,
		Message: locale.Localize(lang, OptSugSubqueryToJoinMessage, nil),
		Actions: []*SugAction{{
			Type:    SugRewriteSQL,
			SQL:     actionSQL,
			Message: locale.Localize(lang, OptSugSubqueryToJoinActionMessage, nil),
		}},
		Reason:   locale.Localize(lang, OptSugSubqueryToJoinReason, nil),
		Priority: 5,
	}}
}

// suggestLargeOffsetRewrite 大偏移量 LIMIT 改写建议
func suggestLargeOffsetRewrite(ctx *AnalyzeContext, issue *Issue) []*Suggestion {
	lang := ctx.Language
	tableName := issue.Table
	if tableName == "" {
		return nil
	}

	var suggestions []*Suggestion

	// 延迟关联改写
	// 延迟关联：先在子查询中只取主键/排序列（走覆盖索引，开销小），再用这些主键回表取完整行
	// 对于 SELECT * FROM t ORDER BY id LIMIT 100000, 10 这样的查询，MySQL 需要扫描前 100010 行再丢弃前 100000行，非常低效
	//           SELECT t.* FROM t
	//   INNER JOIN (
	//       SELECT id FROM t ORDER BY id LIMIT 100000, 10
	//   ) AS tmp ON t.id = tmp.id
	//   子查询 SELECT id FROM t ORDER BY id LIMIT 100000, 10 只需要扫描索引，不需要回表读取完整行数据，所以快得多。
	deferredDemo := "SELECT t.* FROM <table> t INNER JOIN (SELECT <pk> FROM <table> ORDER BY <pk> LIMIT <offset>, <count>) AS tmp ON t.<pk> = tmp.<pk>"
	suggestions = append(suggestions, &Suggestion{
		ID:      nextSuggestionID(),
		IssueID: issue.ID,
		Table:   tableName,
		Message: locale.Localize(lang, OptSugDeferredJoinMessage, nil),
		Actions: []*SugAction{{
			Type:    SugRewriteSQL,
			SQL:     deferredDemo,
			Message: locale.Localize(lang, OptSugDeferredJoinActionMessage, nil),
		}},
		Reason:   locale.Localize(lang, OptSugDeferredJoinReason, nil),
		Priority: 8,
	})

	// 游标分页建议
	cursorDemo := "SELECT * FROM <table> WHERE <pk> > <last_pk_value> ORDER BY <pk> LIMIT <count>"
	suggestions = append(suggestions, &Suggestion{
		ID:      nextSuggestionID(),
		IssueID: issue.ID,
		Table:   tableName,
		Message: locale.Localize(lang, OptSugCursorPageMessage, nil),
		Actions: []*SugAction{{
			Type:    SugRewriteSQL,
			SQL:     cursorDemo,
			Message: locale.Localize(lang, OptSugCursorPageActionMessage, nil),
		}},
		Reason:   locale.Localize(lang, OptSugCursorPageReason, nil),
		Risk:     locale.Localize(lang, OptSugCursorPageRisk, nil),
		Priority: 7,
	})

	return suggestions
}

// suggestNewIndexESR 使用 ESR 方式生成索引建议（复用 candidateIndexesForConjuncts 逻辑）
func suggestNewIndexESR(ctx *AnalyzeContext, issue *Issue) []*Suggestion {
	tableName := issue.Table
	if tableName == "" {
		return nil
	}

	tableNameL := strings.ToLower(tableName)
	tableInfo := ctx.GetTableInfo(tableNameL)
	vt := findVTableForIssue(ctx, issue)

	// 若找不到 vt 或无 WhereDNF，fallback 到简单建议
	if vt == nil || vt.WhereDNF == nil || len(vt.WhereDNF.Conjuncts) == 0 {
		if len(issue.Columns) > 0 {
			return simpleIndexSuggestion(ctx, tableName, issue)
		}
		return nil
	}

	if tableInfo == nil {
		if len(issue.Columns) > 0 {
			return simpleIndexSuggestion(ctx, tableName, issue)
		}
		return nil
	}

	conjuncts := vt.WhereDNF.Conjuncts
	existingIndexes := db.TableIndexesInfo2VirtualIndexes(tableInfo.Indexes)
	ac := &AdvisorContext{AnalyzeContext: ctx}

	candidates := candidateIndexesForConjuncts(ac, vt, tableInfo, conjuncts, existingIndexes)
	if len(candidates) == 0 {
		if len(issue.Columns) > 0 {
			return simpleIndexSuggestion(ctx, tableName, issue)
		}
		return nil
	}

	var suggestions []*Suggestion
	for _, c := range candidates {
		sug := buildIndexSuggestion(ac, tableName, c, issue)
		if sug != nil {
			sug.Priority = calculatePriority(issue)
			verified := verifyIndexCost(ctx, sug)
			if verified != nil {
				suggestions = append(suggestions, verified)
			}
		}
	}

	if len(suggestions) == 0 && len(issue.Columns) > 0 {
		return simpleIndexSuggestion(ctx, tableName, issue)
	}
	return suggestions
}

// verifyIndexCost 对索引建议进行 What-If 代价验证
func verifyIndexCost(ctx *AnalyzeContext, sug *Suggestion) *Suggestion {
	if ctx == nil || !ctx.HasExplain() || ctx.CurrentCost == nil {
		return sug
	}
	ac := &AdvisorContext{AnalyzeContext: ctx}
	return ac.VerifyIndexCost(sug)
}

// generateIndexName 生成索引名
func generateIndexName(tableName string, cols []string) string {
	shortCols := make([]string, len(cols))
	for i, c := range cols {
		// 截取列名前 10 个字符
		if len(c) > 10 {
			shortCols[i] = c[:10]
		} else {
			shortCols[i] = c
		}
	}
	name := fmt.Sprintf("idx_%s_%s", strings.ToLower(tableName), strings.Join(shortCols, "_"))
	// 限制总长度
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// calculatePriority 根据 Issue 严重程度计算建议优先级
func calculatePriority(issue *Issue) int {
	switch issue.Severity {
	case SeverityCritical:
		return 10
	case SeverityError:
		return 8
	case SeverityWarning:
		return 6
	case SeverityNotice:
		return 4
	default:
		return 2
	}
}

// findVTableForIssue 查找 Issue 对应的 VirtualTable
func findVTableForIssue(ctx *AnalyzeContext, issue *Issue) *explain.VirtualTable {
	if ctx.VTable == nil || issue.Table == "" {
		return nil
	}
	return findVTableForTable(ctx.VTable, issue.Table)
}

// uniqueStrings 去重字符串切片
func uniqueStrings(ss []string) []string {
	seen := make(map[string]bool)
	var result []string
	for _, s := range ss {
		if !seen[s] {
			seen[s] = true
			result = append(result, s)
		}
	}
	return result
}

// VerifyIndexCost 对索引建议进行 What-If 代价验证
// 改善不足时会标记为低优先级建议并附加原因
func (ctx *AdvisorContext) VerifyIndexCost(sug *Suggestion) *Suggestion {
	if ctx == nil || !ctx.HasExplain() || ctx.CurrentCost == nil {
		return sug
	}

	if !sug.HasIndexAction() {
		return sug
	}

	// 获取索引列
	indexCols := sug.IndexColumns
	if len(indexCols) == 0 {
		return sug
	}

	// 获取表信息
	tableInfo := ctx.GetTableInfo(strings.ToLower(sug.Table))
	if tableInfo == nil || tableInfo.Stats == nil {
		return sug
	}

	// 1. 构建 VirtualIndex
	vIndex, err := db.CreateVirtualIndex(sug.Table, indexCols, tableInfo.Stats, false)
	if err != nil {
		return sug
	}

	// 2. 收集现有索引 + 新虚拟索引
	existingIndexes := db.TableIndexesInfo2VirtualIndexes(tableInfo.Indexes)
	allIndexes := make([]*db.VirtualIndex, len(existingIndexes)+1)
	copy(allIndexes, existingIndexes)
	allIndexes[len(existingIndexes)] = vIndex

	// 3. 代价估算
	tim := &cost.TableInfoMap{TableInfos: ctx.TableInfos}
	opts := cost.DefaultCostEstimateOptions()
	opts.PriorVirtualIndex = true
	opts.IncludeSortGroupCost = true

	// 找到对应的 VirtualTable 子树
	vt := findVTableForTable(ctx.VTable, sug.Table)
	if vt == nil {
		return sug
	}

	newCost := cost.EstimateCost80ForNewIndex(
		ctx.DBCtx, allIndexes, vt, *tim, opts,
	)

	if newCost == nil || newCost.TotalCost <= 0 {
		return sug
	}

	// 4. 计算改善比例
	currentCost := ctx.CurrentCost.TotalCost
	optimizedCost := newCost.TotalCost
	improvement := improvementPercent(currentCost, optimizedCost)
	reduced := rowsReduced(ctx.CurrentCost, newCost)
	before := costSnapshotFromQueryCost(ctx.CurrentCost)
	after := costSnapshotFromQueryCost(newCost)

	// 5. 低效建议：improvement 不足且无本质改善，标记为低优先级并附加说明
	isLowImprovement := improvement < ctx.Config.MinImprovementPercent &&
		!hasQualitativeImprovement(before, after, reduced, ctx.Config.MinRowsReducedPercent)
	if isLowImprovement {
		markLowImprovementSuggestion(sug, ctx.Language, before, after, improvement, reduced, ctx.Config)
	}

	// 6. 附加代价对比
	sug.Cost = &CostComparison{
		Before:      *before,
		After:       *after,
		Improvement: improvement,
		RowsReduced: reduced,
	}

	// 7. 根据改善幅度调整优先级
	if improvement >= 100 {
		sug.Priority = 10
	}

	// 8. 索引列数和表索引数量的风险提示
	lang := ctx.Language
	if len(indexCols) > 6 {
		sug.Risk = appendRisk(sug.Risk, locale.Localize(lang, OptCostTooManyIndexCols, map[string]interface{}{
			"Count": len(indexCols),
		}))
		sug.Priority--
	}
	if tableInfo.Indexes != nil && len(tableInfo.Indexes) > ctx.Config.MaxIndexesPerTable {
		sug.Risk = appendRisk(sug.Risk, locale.Localize(lang, OptCostTooManyIndexes, map[string]interface{}{
			"Count": len(tableInfo.Indexes),
		}))
	}

	return sug
}

// accessMethodRank 返回访问方式的质量等级（越高越好）
func accessMethodRank(method string) int {
	switch cost.AccessMethod(method) {
	case cost.AccessMethodConstRow:
		return 5
	case cost.AccessMethodIndexEqRef:
		return 4
	case cost.AccessMethodIndexRef:
		return 3
	case cost.AccessMethodIndexRangeScan:
		return 2
	case cost.AccessMethodIndexScan:
		return 1
	case cost.AccessMethodTableScan:
		return 0
	default:
		return 0
	}
}

// hasQualitativeImprovement 判断优化前后是否存在本质改善
// 综合判断 AccessMethod 是否升级、NeedsSorting 是否消除、RowsReduced 是否显著
// minRowsReducedPct: 扫描行数降低百分比阈值（来自 Config.MinRowsReducedPercent）
func hasQualitativeImprovement(before, after *CostSnapshot, rowsReducedPct, minRowsReducedPct float64) bool {
	if before == nil || after == nil {
		return false
	}

	// 1. AccessMethod 有质的提升（等级变高）
	if accessMethodRank(after.AccessMethod) > accessMethodRank(before.AccessMethod) {
		return true
	}

	// 2. 排序需求被消除
	if before.NeedsSorting && !after.NeedsSorting {
		return true
	}

	// 3. 扫描行数显著降低
	if rowsReducedPct >= minRowsReducedPct {
		return true
	}

	return false
}

// rowsReduced 计算扫描行数降低百分比
func rowsReduced(current, newCost *cost.QueryCost) float64 {
	if current == nil || newCost == nil || current.EstimatedRows == 0 {
		return 0
	}
	return float64(current.EstimatedRows-newCost.EstimatedRows) / float64(current.EstimatedRows) * 100
}

// appendRisk 追加风险说明
func appendRisk(existing string, msg string) string {
	if existing == "" {
		return msg
	}
	return existing + "; " + msg
}

// markLowImprovementSuggestion 将 suggestion 标记为低效建议，降低优先级并追加细粒度原因
// 保留原始 Message 和 Reason（如覆盖索引信息、ESR/ERS 策略等），在其后追加低效说明
func markLowImprovementSuggestion(sug *Suggestion, lang string,
	before, after *CostSnapshot, improvement, reduced float64, config *OptimizeConfig) {

	sug.Priority = 1

	// 追加低效说明到 Message，保留原始内容
	lowMsg := locale.Localize(lang, OptSugIndexLowImprovementMessage, nil)
	if sug.Message != "" {
		sug.Message = sug.Message + " (" + lowMsg + ")"
	} else {
		sug.Message = lowMsg
	}

	// 构建细粒度原因
	var lowReasons []string
	lowReasons = append(lowReasons, locale.Localize(lang, OptSugIndexLowImprovementReason, map[string]interface{}{
		"Improvement": fmt.Sprintf("%.1f", improvement),
		"Threshold":   fmt.Sprintf("%.0f", config.MinImprovementPercent),
	}))
	if before != nil && after != nil {
		if before.AccessMethod == after.AccessMethod {
			lowReasons = append(lowReasons, locale.Localize(lang, OptSugIndexAccessMethodUnchanged, map[string]interface{}{
				"Method": before.AccessMethod,
			}))
		}
		if reduced < config.MinRowsReducedPercent {
			lowReasons = append(lowReasons, locale.Localize(lang, OptSugIndexRowsNotReduced, map[string]interface{}{
				"RowsReduced": fmt.Sprintf("%.1f", reduced),
			}))
		}
		if before.NeedsSorting && after.NeedsSorting {
			lowReasons = append(lowReasons, locale.Localize(lang, OptSugIndexStillNeedsSorting, nil))
		}
	}

	// 追加到原始 Reason 后面
	lowReason := strings.Join(lowReasons, "; ")
	if sug.Reason != "" {
		sug.Reason = sug.Reason + "; " + lowReason
	} else {
		sug.Reason = lowReason
	}
}
