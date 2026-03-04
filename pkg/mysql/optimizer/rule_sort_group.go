package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
)

// SortGroupRule 排序/分组规则
// 通过 EXPLAIN 结果分析排序和分组问题，并生成索引建议
type SortGroupRule struct{ BaseRule }

func (r *SortGroupRule) Name() string               { return "sort_group" }
func (r *SortGroupRule) SubRules() []string         { return []string{"filesort", "temp_table"} }
func (r *SortGroupRule) Requires() AnalyzerRequires { return RequiresExplain }

func (r *SortGroupRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	if ctx.VTable == nil {
		return &RuleResult{Rule: r.Name()}
	}

	result := &RuleResult{Rule: r.Name()}
	tables := ctx.AllPhyTables
	for i, pt := range tables {
		if pt.TableAccess == nil {
			continue
		}
		if ctx.IsEnabled("sort_group.filesort") {
			result.Issues = append(result.Issues, r.checkFilesort(ctx, pt, i)...)
		}
		if ctx.IsEnabled("sort_group.temp_table") {
			result.Issues = append(result.Issues, r.checkTempTable(ctx, pt, i)...)
		}
	}

	return result
}

// checkFilesort 文件排序检测
func (r *SortGroupRule) checkFilesort(ctx *AnalyzeContext, pt *explain.VirtualTable, idx int) []*Issue {
	ta := pt.TableAccess
	if !ta.UsingFilesort {
		return nil
	}

	rows := ta.RowsExaminedPerScan
	severity := SeverityWarning
	if rows > 10000 {
		severity = SeverityError
	}

	lang := ctx.Language
	tableName := pt.GetRealNameO()
	return []*Issue{{
		ID:          nextIssueID("EXP"),
		Source:      SourceExplain,
		Category:    IssueCategorySortGrp,
		Type:        IssueFilesort,
		Severity:    r.GetSeverity(IssueFilesort, severity),
		Clause:      "PLAN",
		Table:       tableName,
		ExplainLine: idx,
		Message: locale.Localize(lang, OptFilesortMessage, map[string]any{
			"Table": tableName, "Rows": rows,
		}),
		Detail:     locale.Localize(lang, OptFilesortDetail, nil),
		Extra:      "Using filesort",
		Rows:       rows,
		AccessType: ta.AccessType,
		CurrentKey: ta.RawKey,
	}}
}

// checkTempTable 临时表检测
func (r *SortGroupRule) checkTempTable(ctx *AnalyzeContext, pt *explain.VirtualTable, idx int) []*Issue {
	ta := pt.TableAccess
	if !ta.UsingTemporaryTable {
		return nil
	}

	lang := ctx.Language
	tableName := pt.GetRealNameO()
	return []*Issue{{
		ID:          nextIssueID("EXP"),
		Source:      SourceExplain,
		Category:    IssueCategorySortGrp,
		Type:        IssueTempTable,
		Severity:    r.GetSeverity(IssueTempTable, SeverityError),
		Clause:      "PLAN",
		Table:       tableName,
		ExplainLine: idx,
		Message: locale.Localize(lang, OptTempTableMessage, map[string]any{
			"Table": tableName,
		}),
		Detail:     locale.Localize(lang, OptTempTableDetail, nil),
		Extra:      "Using temporary",
		Rows:       ta.RowsExaminedPerScan,
		AccessType: ta.AccessType,
		CurrentKey: ta.RawKey,
	}}
}
