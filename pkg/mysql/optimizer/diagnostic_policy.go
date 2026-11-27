package optimizer

import "github.com/mgtv-tech/sql-gunyu/pkg/analysis"

func resolvedDiagnosticPolicy(policy analysis.DiagnosticPolicy) analysis.DiagnosticPolicy {
	resolved, err := policy.Resolve()
	if err != nil {
		resolved, _ = analysis.DefaultDiagnosticPolicy().Resolve()
	}
	return resolved
}

func ctxDiagnosticPolicy(ctx *AnalyzeContext) analysis.DiagnosticPolicy {
	if ctx == nil {
		return analysis.DefaultDiagnosticPolicy()
	}
	return ctx.DiagnosticPolicy
}

func diagnosticThresholds(ctx *AnalyzeContext) analysis.DiagnosticThresholds {
	return resolvedDiagnosticPolicy(ctxDiagnosticPolicy(ctx)).Thresholds
}

func joinFullScanSeverity(ctx *AnalyzeContext, scannedRows, tableRows int64) analysis.Severity {
	thresholds := diagnosticThresholds(ctx)
	if tableRows >= thresholds.LargeTableRows {
		return analysis.SeverityError
	}
	if scannedRows > 0 && scannedRows < thresholds.LargeScanRows {
		return analysis.SeverityInfo
	}
	return analysis.SeverityWarning
}

func sortOperationSeverity(ctx *AnalyzeContext, rows int64) analysis.Severity {
	thresholds := diagnosticThresholds(ctx)
	if rows >= thresholds.LargeSortRows {
		return analysis.SeverityError
	}
	if rows > 0 && rows < thresholds.LargeSortRows/10 {
		return analysis.SeverityInfo
	}
	return analysis.SeverityWarning
}

func applyDiagnosticSeverityPolicy(issues []*Issue, policy analysis.SeverityPolicy) {
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		if severity, ok := policy.Overrides[string(issue.Type)]; ok {
			issue.Severity = severity
			continue
		}
		if severity, ok := policy.Overrides[issue.Rule]; ok {
			issue.Severity = severity
		}
	}
}

func applyRulePriorityOverrides(issues []*Issue, overrides map[IssueType]int) {
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		priority, ok := overrides[issue.Type]
		if !ok {
			continue
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion != nil {
				suggestion.Priority = priority
			}
		}
	}
}
