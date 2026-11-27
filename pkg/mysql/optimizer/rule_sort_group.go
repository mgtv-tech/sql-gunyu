package optimizer

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

// SortGroupRule 排序/分组规则
// 通过 EXPLAIN 结果分析排序和分组问题，并生成索引建议
type SortGroupRule struct{}

func (r *SortGroupRule) Name() string       { return "sort_group" }
func (r *SortGroupRule) SubRules() []string { return checkNames(r.Checks()) }

// Checks declares execution dependencies for each selectable check.
func (r *SortGroupRule) Checks() []RuleCheck {
	return []RuleCheck{
		{Name: "filesort", Requires: RequiresExplain | RequiresMetadata},
		{Name: "temp_table", Requires: RequiresExplain | RequiresMetadata},
	}
}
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
			issues := bindIssuesToVirtualTable(r.checkFilesort(ctx, pt, i), pt)
			annotatePlanIssueIdentity(pt, issues)
			result.Issues = append(result.Issues, issues...)
			for _, issue := range issues {
				result.sortGroupAssessments = append(result.sortGroupAssessments, sortGroupAssessmentFromIssue(pt, issue))
			}
		}
		if ctx.IsEnabled("sort_group.temp_table") {
			issues := bindIssuesToVirtualTable(r.checkTempTable(ctx, pt, i), pt)
			annotatePlanIssueIdentity(pt, issues)
			result.Issues = append(result.Issues, issues...)
			for _, issue := range issues {
				result.sortGroupAssessments = append(result.sortGroupAssessments, sortGroupAssessmentFromIssue(pt, issue))
			}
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
	severity := sortOperationSeverity(ctx, rows)
	tableName := pt.GetRealNameO()
	return []*Issue{{
		ID:           nextIssueID("EXP"),
		Source:       SourceExplain,
		Category:     IssueCategorySortGrp,
		Type:         IssueFilesort,
		Severity:     severity,
		Clause:       "PLAN",
		Table:        tableName,
		TableAlias:   relationAlias(pt),
		QueryBlockID: queryBlockID(pt),
		ExplainLine:  idx,
		Message: ctx.Localize(OptFilesortMessage, map[string]any{
			"Table": tableName, "Rows": rows,
		}),
		MessageRef: NewMessageRef(OptFilesortMessage, map[string]any{
			"Table": tableName, "Rows": rows,
		}),
		Detail:     ctx.Localize(OptFilesortDetail, nil),
		DetailRef:  NewMessageRef(OptFilesortDetail, nil),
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
	tableName := pt.GetRealNameO()
	return []*Issue{{
		ID:           nextIssueID("EXP"),
		Source:       SourceExplain,
		Category:     IssueCategorySortGrp,
		Type:         IssueTempTable,
		Severity:     sortOperationSeverity(ctx, ta.RowsExaminedPerScan),
		Clause:       "PLAN",
		Table:        tableName,
		TableAlias:   relationAlias(pt),
		QueryBlockID: queryBlockID(pt),
		ExplainLine:  idx,
		Message: ctx.Localize(OptTempTableMessage, map[string]any{
			"Table": tableName,
		}),
		MessageRef: NewMessageRef(OptTempTableMessage, map[string]any{
			"Table": tableName,
		}),
		Detail:     ctx.Localize(OptTempTableDetail, nil),
		DetailRef:  NewMessageRef(OptTempTableDetail, nil),
		Extra:      "Using temporary",
		Rows:       ta.RowsExaminedPerScan,
		AccessType: ta.AccessType,
		CurrentKey: ta.RawKey,
	}}
}
