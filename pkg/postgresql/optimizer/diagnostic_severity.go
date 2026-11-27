package optimizer

import (
	"math"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func resolvedDiagnosticPolicy(policy analysis.DiagnosticPolicy) analysis.DiagnosticPolicy {
	resolved, err := policy.Resolve()
	if err != nil {
		resolved, _ = analysis.DefaultDiagnosticPolicy().Resolve()
	}
	return resolved
}

func diagnosticPolicyUnset(policy analysis.DiagnosticPolicy) bool {
	return policy.Thresholds == (analysis.DiagnosticThresholds{}) && policy.Severity.Overrides == nil
}

func contextDiagnosticPolicy(ctx *AnalyzeContext) analysis.DiagnosticPolicy {
	if ctx == nil {
		return analysis.DefaultDiagnosticPolicy()
	}
	return resolvedDiagnosticPolicy(ctx.DiagnosticPolicy)
}

// catalogRelationRows returns table-cardinality evidence without merging it
// with plan-node work estimates. The two values describe different evidence
// dimensions and are combined only by the concrete rule that understands them.
func catalogRelationRows(ctx *AnalyzeContext, node *explain.PlanNode) (int64, bool) {
	if node == nil {
		return 0, false
	}
	if ctx == nil {
		return 0, false
	}
	relation := uniquePlanRelation(ctx.Relations, node)
	if relation == nil || math.IsNaN(relation.Tuples) || math.IsInf(relation.Tuples, 0) || relation.Tuples < 0 {
		return 0, false
	}
	if relation.Tuples >= float64(math.MaxInt64) {
		return math.MaxInt64, true
	}
	return int64(math.Ceil(relation.Tuples)), true
}

func sequentialScanSeverity(ctx *AnalyzeContext, scannedRows, tableRows int64) analysis.Severity {
	thresholds := contextDiagnosticPolicy(ctx).Thresholds
	if tableRows >= thresholds.LargeTableRows {
		return analysis.SeverityError
	}
	if scannedRows > 0 && scannedRows < thresholds.LargeScanRows {
		return analysis.SeverityInfo
	}
	return analysis.SeverityWarning
}

func explicitSortSeverity(ctx *AnalyzeContext, rows int64) analysis.Severity {
	thresholds := contextDiagnosticPolicy(ctx).Thresholds
	if rows >= thresholds.LargeSortRows {
		return analysis.SeverityError
	}
	if rows > 0 && rows < thresholds.LargeSortRows/10 {
		return analysis.SeverityInfo
	}
	return analysis.SeverityWarning
}

func windowSortSeverity(ctx *AnalyzeContext, rows int64) analysis.Severity {
	threshold := contextDiagnosticPolicy(ctx).Thresholds.LargeSortRows
	if rows >= threshold {
		return analysis.SeverityError
	}
	return analysis.SeverityWarning
}

func aggregationInputSeverity(ctx *AnalyzeContext, rows int64) analysis.Severity {
	if rows >= contextDiagnosticPolicy(ctx).Thresholds.LargeScanRows {
		return analysis.SeverityError
	}
	return analysis.SeverityWarning
}

func materializationSeverity(ctx *AnalyzeContext, rows int64) analysis.Severity {
	if rows >= contextDiagnosticPolicy(ctx).Thresholds.LargeScanRows {
		return analysis.SeverityError
	}
	return analysis.SeverityWarning
}

func planIssueSource(catalogUsed bool) analysis.IssueSource {
	if catalogUsed {
		return analysis.IssueSourceCombined
	}
	return analysis.IssueSourceExplain
}

func runtimeIssueSeverity(ctx *AnalyzeContext, ruleName string, node *explain.PlanNode, stats explain.RuntimeStats) analysis.Severity {
	switch ruleName {
	case "PG.SORT_DISK_SPILL":
		rows := float64(node.PlanRows)
		if stats.ActualRows.Valid && stats.ActualRows.Value > rows {
			rows = stats.ActualRows.Value
		}
		if rows >= float64(contextDiagnosticPolicy(ctx).Thresholds.LargeSortRows) {
			return analysis.SeverityError
		}
	case "PG.HASH_BATCH_SPILL":
		rows := float64(node.PlanRows)
		if inputRows := maximumChildRows(node); inputRows > node.PlanRows {
			rows = float64(inputRows)
		}
		if stats.ActualRows.Valid && stats.ActualRows.Value > rows {
			rows = stats.ActualRows.Value
		}
		if rows >= float64(contextDiagnosticPolicy(ctx).Thresholds.LargeScanRows) {
			return analysis.SeverityError
		}
	}
	return analysis.SeverityWarning
}

func applyDiagnosticSeverityPolicy(issues []*analysis.Issue, policy analysis.SeverityPolicy) {
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		if severity, ok := policy.Overrides[issue.Type]; ok {
			issue.Severity = severity
			continue
		}
		if severity, ok := policy.Overrides[issue.Rule]; ok {
			issue.Severity = severity
		}
	}
}
