package optimizer

import (
	"fmt"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
)

// JoinRule JOIN 规则
// 通过 EXPLAIN 结果分析 JOIN 相关问题，并生成索引建议
type JoinRule struct{ BaseRule }

func (r *JoinRule) Name() string { return "join" }
func (r *JoinRule) SubRules() []string {
	return []string{"full_scan", "driver_table", "buffer", "no_index"}
}
func (r *JoinRule) Requires() AnalyzerRequires { return RequiresExplain }

func (r *JoinRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	if ctx.VTable == nil || ctx.ExplainJSON == nil || ctx.ExplainJSON.QueryBlock == nil {
		return &RuleResult{Rule: r.Name()}
	}

	// 从 EXPLAIN JSON 获取执行顺序：第一个是驱动表，后续是被驱动表
	joinOrder := explain.GetExplainJoinOrder(ctx.ExplainJSON.QueryBlock)
	if len(joinOrder) <= 1 {
		return &RuleResult{Rule: r.Name()}
	}

	// 构建表名到 VirtualTable 的映射
	allTables := ctx.VTable.AllPhysicalTables()
	tableByName := make(map[string]*explain.VirtualTable, len(allTables))
	for _, pt := range allTables {
		name := pt.GetNameL()
		if name == "" {
			name = pt.GetRealNameL()
		}
		if _, exists := tableByName[name]; !exists {
			tableByName[name] = pt
		}
	}

	// 按 EXPLAIN 执行顺序匹配 VirtualTable
	var orderedTables []*explain.VirtualTable
	for _, name := range joinOrder {
		if pt, ok := tableByName[name]; ok {
			orderedTables = append(orderedTables, pt)
		}
	}
	if len(orderedTables) <= 1 {
		return &RuleResult{Rule: r.Name()}
	}

	result := &RuleResult{Rule: r.Name()}

	// orderedTables[0] 是驱动表，orderedTables[1:] 是被驱动表
	// 但是可能一种情况是：A join B，A的join字段没有索引，B的join字段有索引，
	// 所以A只能是驱动表，而实际B作为驱动表更优，所以最好两个表都做检查
	for i := 0; i < len(orderedTables); i++ {
		pt := orderedTables[i]
		if pt.TableAccess == nil {
			continue
		}

		if ctx.IsEnabled("join.full_scan") {
			result.Issues = append(result.Issues, r.checkJoinType(ctx, pt, i)...)
		}
		if ctx.IsEnabled("join.buffer") {
			result.Issues = append(result.Issues, r.checkJoinBuffer(ctx, pt, i)...)
		}

		// checkJoinIndex + 内联索引建议
		if ctx.IsEnabled("join.no_index") {
			joinIssues := r.checkJoinIndex(ctx, pt, i)
			result.Issues = append(result.Issues, joinIssues...)
			for _, issue := range joinIssues {
				if issue.Type == IssueJoinNoIndex && len(issue.Columns) > 0 {
					sugs := simpleIndexSuggestion(ctx, issue.Table, issue)
					for _, sug := range sugs {
						sug.Priority = r.GetPriority(issue.Type, sug.Priority)
					}
					issue.Suggestions = append(issue.Suggestions, sugs...)
				}
			}
		}
	}

	// 检查驱动表选择
	if ctx.IsEnabled("join.driver_table") {
		result.Issues = append(result.Issues, r.checkDriverTable(ctx, orderedTables)...)
	}
	return result
}

// checkJoinType JOIN 类型检查
func (r *JoinRule) checkJoinType(ctx *AnalyzeContext, pt *explain.VirtualTable, idx int) []*Issue {
	ta := pt.TableAccess
	if !ta.AccessIsAll() && !ta.AccessIsIndex() {
		return nil
	}

	lang := ctx.Language
	tableName := pt.GetRealNameO()
	severity := SeverityWarning
	if ta.AccessIsAll() && ta.RowsExaminedPerScan > 10000 {
		severity = SeverityError
	}

	return []*Issue{{
		ID:          nextIssueID("EXP"),
		Source:      SourceExplain,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinFullScan,
		Severity:    r.GetSeverity(IssueJoinFullScan, severity),
		Table:       tableName,
		ExplainLine: idx,
		Message: locale.Localize(lang, OptJoinFullScanMessage, map[string]any{
			"Table": tableName, "AccessType": ta.AccessType, "Rows": ta.RowsExaminedPerScan,
		}),
		Detail:     locale.Localize(lang, OptJoinFullScanDetail, nil),
		AccessType: ta.AccessType,
		Rows:       ta.RowsExaminedPerScan,
		Filtered:   ta.Filtered,
	}}
}

// checkDriverTable 驱动表选择检测
func (r *JoinRule) checkDriverTable(ctx *AnalyzeContext, tables []*explain.VirtualTable) []*Issue {
	if len(tables) < 2 {
		return nil
	}

	driver := tables[0]
	if driver.TableAccess == nil {
		return nil
	}
	driverRows := driver.TableAccess.RowsExaminedPerScan

	// 检查是否有被驱动表行数远小于驱动表
	for i := 1; i < len(tables); i++ {
		inner := tables[i]
		if inner.TableAccess == nil {
			continue
		}

		innerInfo := ctx.GetTableInfo(inner.GetRealNameL())
		if innerInfo == nil {
			continue
		}
		innerTotalRows := innerInfo.GetTableRows()
		if innerTotalRows <= 0 {
			continue
		}

		if float64(driverRows) > float64(innerTotalRows)*ctx.Config.DriverTableRowRatio {
			lang := ctx.Language
			driverName := driver.GetRealNameO()
			innerName := inner.GetRealNameO()
			ratio := fmt.Sprintf("%.1f", float64(driverRows)/float64(innerTotalRows))
			return []*Issue{{
				ID:       nextIssueID("EXP"),
				Source:   SourceExplain,
				Category: IssueCategoryJoin,
				Type:     IssueBadDriverTable,
				Severity: r.GetSeverity(IssueBadDriverTable, SeverityWarning),
				Table:    driverName,
				Message: locale.Localize(lang, OptBadDriverTableMessage, map[string]any{
					"Driver": driverName, "DriverRows": driverRows,
					"Inner": innerName, "InnerRows": innerTotalRows,
				}),
				Detail: locale.Localize(lang, OptBadDriverTableDetail, map[string]any{
					"Ratio": ratio,
				}),
				Rows: driverRows,
			}}
		}
	}
	return nil
}

// checkJoinBuffer JOIN 缓冲区使用检测
func (r *JoinRule) checkJoinBuffer(ctx *AnalyzeContext, pt *explain.VirtualTable, idx int) []*Issue {
	ta := pt.TableAccess
	if ta.UsingJoinBuffer == "" {
		return nil
	}

	lang := ctx.Language
	tableName := pt.GetRealNameO()
	return []*Issue{{
		ID:          nextIssueID("EXP"),
		Source:      SourceExplain,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinBufferUsed,
		Severity:    r.GetSeverity(IssueJoinBufferUsed, SeverityWarning),
		Table:       tableName,
		ExplainLine: idx,
		Message: locale.Localize(lang, OptJoinBufferMessage, map[string]any{
			"Table": tableName, "Buffer": ta.UsingJoinBuffer,
		}),
		Detail:     locale.Localize(lang, OptJoinBufferDetail, nil),
		AccessType: ta.AccessType,
		Extra:      fmt.Sprintf("Using join buffer (%s)", ta.UsingJoinBuffer),
		Rows:       ta.RowsExaminedPerScan,
	}}
}

// checkJoinIndex 被驱动表 JOIN 列无索引检测
func (r *JoinRule) checkJoinIndex(ctx *AnalyzeContext, pt *explain.VirtualTable, idx int) []*Issue {
	ta := pt.TableAccess
	if !ta.AccessIsAll() || len(ta.Keys) > 0 {
		return nil
	}

	tableName := pt.GetRealNameL()
	tableInfo := ctx.GetTableInfo(tableName)
	if tableInfo == nil {
		return nil
	}

	// 获取 JOIN 条件列
	var joinCols []string
	if pt.JoinFields != nil {
		for _, f := range pt.JoinFields.All() {
			if f.Column != nil {
				if f.Column.GetResolvedTableNameL() == tableName ||
					f.Column.GetRealTableNameL() == tableName {
					joinCols = append(joinCols, f.Column.Name.O)
				}
			}
		}
	}

	if len(joinCols) == 0 {
		return nil
	}
	joinCols = sanitizeIndexColumns(joinCols)
	if len(joinCols) == 0 {
		return nil
	}

	// 检查 JOIN 列是否有索引
	hasIndex := false
	for _, col := range joinCols {
		if colIndexes, ok := tableInfo.ColIndexes[strings.ToLower(col)]; ok && len(colIndexes) > 0 {
			hasIndex = true
			break
		}
	}

	if hasIndex {
		return nil
	}

	lang := ctx.Language
	tableNameO := pt.GetRealNameO()
	return []*Issue{{
		ID:          nextIssueID("EXP"),
		Source:      SourceExplain,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinNoIndex,
		Severity:    r.GetSeverity(IssueJoinNoIndex, SeverityError),
		Table:       tableNameO,
		Columns:     joinCols,
		ExplainLine: idx,
		Message: locale.Localize(lang, OptJoinNoIndexMessage, map[string]any{
			"Table": tableNameO, "Columns": strings.Join(joinCols, ", "),
		}),
		Detail:     locale.Localize(lang, OptJoinNoIndexDetail, nil),
		AccessType: ta.AccessType,
		Rows:       ta.RowsExaminedPerScan,
	}}
}
