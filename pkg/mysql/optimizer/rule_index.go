package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// TableIndexRule 动态索引规则
type TableIndexRule struct{ BaseRule }

func (r *TableIndexRule) Name() string { return "table_index" }
func (r *TableIndexRule) SubRules() []string {
	return []string{"full_scan", "poor_selectivity", "force_index", "implicit_conversion"}
}
func (r *TableIndexRule) Requires() AnalyzerRequires { return RequiresExplain }

func (r *TableIndexRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	if ctx.VTable == nil {
		return &RuleResult{Rule: r.Name()}
	}

	result := &RuleResult{Rule: r.Name()}
	tables := ctx.AllPhyTables
	for _, pt := range tables {
		ta := pt.TableAccess
		if ta == nil {
			continue
		}

		tableNameL := pt.GetRealNameL()
		tableNameO := pt.GetRealNameO()
		tableInfo := ctx.TableInfoOf(pt)
		if tableInfo == nil {
			continue
		}

		// 小表不做优化，但如果是全表扫描则提示
		if tableInfo.GetTableRows() > 0 && tableInfo.GetTableRows() < ctx.Config.MinTableRows {
			// 如果是全表扫描才进行提示
			if ta.AccessIsAll() || ta.NoPossibleIndex() {
				issueID := nextIssueID("OPT")
				issue := &Issue{
					ID:       issueID,
					Source:   SourceExplain,
					Category: IssueCategoryIndex,
					Type:     IssueFullTableScan,
					Severity: SeverityNotice,
					Clause:   "PLAN",
					Table:    tableNameO,
					Message: ctx.Localize(OptSmallTableWarning, map[string]any{
						"Table": tableNameO, "Rows": tableInfo.GetTableRows(),
					}),
					MessageRef: NewMessageRef(OptSmallTableWarning, map[string]any{
						"Table": tableNameO, "Rows": tableInfo.GetTableRows(),
					}),
				}
				issue.Suggestions = append(issue.Suggestions, &Suggestion{
					ID:      nextSuggestionID(),
					IssueID: issueID,
					Table:   tableNameO,
					Message: ctx.Localize(OptSmallTableWarning, map[string]any{
						"Table": tableNameO, "Rows": tableInfo.GetTableRows(),
					}),
					MessageRef: NewMessageRef(OptSmallTableWarning, map[string]any{
						"Table": tableNameO, "Rows": tableInfo.GetTableRows(),
					}),
					Priority: 1,
				})
				result.Issues = append(result.Issues, bindIssuesToVirtualTable([]*Issue{issue}, pt)...)
			}
			continue
		}

		existingIndexes := tableInfo.GetVirtualIndexes()

		hints := collectIndexHintsFromVTable(ctx.VTable, tableNameL)
		if len(hints) > 0 {
			result.Issues = append(result.Issues, bindIssuesToVirtualTable(handleHintScenario(&AdvisorContext{AnalyzeContext: ctx}, pt, tableInfo, hints, existingIndexes), pt)...)
			continue
		}

		// vtable 中的CNF是没有包含函数操作的列的

		// 如果
		// - 没有用索引：
		//    - 有没有覆盖的CNF？
		//    - 索引不佳
		// - 用了索引：索引不佳，或者SQL不佳

		// 按现有索引将 WHERE 条件的 conjuncts 分为无覆盖和有覆盖两组
		uncovered, covered := classifyCNFs(pt, tableInfo, existingIndexes, tableNameL)
		if len(uncovered) > 0 {
			result.Issues = append(result.Issues, bindIssuesToVirtualTable(handleMissingIndexByNew(&AdvisorContext{AnalyzeContext: ctx}, pt, tableInfo, uncovered, existingIndexes), pt)...)
		} else if len(covered) > 0 {
			result.Issues = append(result.Issues, bindIssuesToVirtualTable(handleOptimizationScenario(&AdvisorContext{AnalyzeContext: ctx}, pt, tableInfo, covered, existingIndexes), pt)...)
		} else {
			// 没有CNF，则检查是否有排序或者分组
			if pt.OrderFields.Len() > 0 || pt.GroupFields.Len() > 0 {
				result.Issues = append(result.Issues, bindIssuesToVirtualTable(handleOptimizationScenario(&AdvisorContext{AnalyzeContext: ctx}, pt, tableInfo, covered, existingIndexes), pt)...)
			}
		}
	}

	// 应用 Severity/Priority 覆盖（内部 helper 函数无法直接访问 BaseRule）
	for _, issue := range result.Issues {
		issue.Severity = r.GetSeverity(issue.Type, issue.Severity)
		for _, sug := range issue.Suggestions {
			sug.Priority = r.GetPriority(issue.Type, sug.Priority)
		}
	}

	return result
}

// classifyCNFs 将 WhereDNF 的 conjuncts 分为有索引覆盖和无索引覆盖两组
func classifyCNFs(pt *explain.VirtualTable, tableInfo *db.TableInfo,
	existingIndexes []*db.VirtualIndex, tableNameL string) (uncovered, covered []*explain.Conjunct) {
	if pt.WhereDNF == nil || len(pt.WhereDNF.Conjuncts) == 0 {
		return nil, nil
	}

	for _, conj := range pt.WhereDNF.Conjuncts {
		if conj.OpConditions == nil || conj.OpConditions.Len() == 0 {
			continue
		}
		if conjunctHasAnyIndex(conj, existingIndexes, tableNameL) {
			covered = append(covered, conj)
		} else {
			uncovered = append(uncovered, conj)
		}
	}
	return
}

// handleHintScenario 处理索引提示场景
// 对每个 hint 做三路代价比较: costWithHint / costWithoutHint / costWithNewIndex
// 决策结果生成结构化候选，由整查询 what-if 统一量化 hint 对查询代价的影响
func handleHintScenario(ctx *AdvisorContext, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, hints []*indexHintInfo, allIndexes []*db.VirtualIndex) []*Issue {

	if tableInfo == nil || !tableInfo.HasStats() {
		return nil
	}

	var issues []*Issue
	for _, hint := range hints {

		// Step 1: costWithHint — 模拟 hint 生效时的索引集合
		hintIndexes := filterIndexes(allIndexes, hint, hint.HintType == parser.IndexHintForce)
		var costWithHint *cost.QueryCost
		if len(hintIndexes) > 0 {
			costWithHint = evaluateCostWithIndexes(ctx, hintIndexes, pt, tableInfo,
				hint.HintType == parser.IndexHintForce)
		}

		// Step 2: costWithoutHint — 用全部索引（优化器自由选择）
		costWithoutHint := evaluateCostWithIndexes(ctx, allIndexes, pt, tableInfo, false)

		// Step 3: 生成新候选并计算 costWithNewIndex
		// @TODO

		// Step 4: 决策
		issues = append(issues, makeHintDecision(ctx, pt, hint, costWithHint, costWithoutHint, nil, nil, tableInfo)...)
	}

	return issues
}
