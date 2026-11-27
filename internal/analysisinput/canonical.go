package analysisinput

import (
	"encoding/json"
	"fmt"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"sort"
)

// Canonicalize sorts and deduplicates result slices so JSON output does not
// depend on map traversal or discovery order.
func (result *Result) Canonicalize() {
	if result == nil {
		return
	}
	result.Capabilities = canonicalCapabilities(result.Capabilities)
	result.Issues = canonicalIssues(result.Issues)
	result.TablesAnalyzed = canonicalRelations(result.TablesAnalyzed)
	result.Warnings = canonicalDiagnostics(result.Warnings)
	result.Unsupported = canonicalDiagnostics(result.Unsupported)
	canonicalNativeExplain(result.NativeExplain)
	canonicalWhatIf(result.WhatIf)
	canonicalLogicalRewrites(result.LogicalRewrites)
}

func canonicalLogicalRewrites(report *analysis.LogicalRewriteReport) {
	if report == nil {
		return
	}
	for i := range report.Attempts {
		report.Attempts[i].QualificationReasons = canonicalStrings(report.Attempts[i].QualificationReasons)
		report.Attempts[i].EvidenceIdentities = canonicalStrings(report.Attempts[i].EvidenceIdentities)
		report.Attempts[i].Limitations = canonicalStrings(report.Attempts[i].Limitations)
	}
	sort.SliceStable(report.Attempts, func(i, j int) bool {
		return logicalRewriteAttemptKey(report.Attempts[i]) < logicalRewriteAttemptKey(report.Attempts[j])
	})
	report.Attempts = dedupeSlice(report.Attempts, func(left, right analysis.LogicalRewriteAttempt) bool {
		return logicalRewriteAttemptKey(left) == logicalRewriteAttemptKey(right)
	})
}

func logicalRewriteAttemptKey(attempt analysis.LogicalRewriteAttempt) string {
	payload, err := json.Marshal(attempt)
	if err == nil {
		return string(payload)
	}
	// analysis.LogicalRewriteAttempt contains only deterministic public value fields.
	// Keep Canonicalize total even if a caller supplied an invalid JSON float
	// such as NaN; the Go-syntax fallback still distinguishes the full payload.
	return fmt.Sprintf("%#v", attempt)
}

func canonicalCapabilities(values []analysis.CapabilityStatus) []analysis.CapabilityStatus {
	sort.SliceStable(values, func(i, j int) bool {
		if values[i].ID != values[j].ID {
			return values[i].ID < values[j].ID
		}
		if values[i].Status != values[j].Status {
			return values[i].Status < values[j].Status
		}
		return values[i].Reason < values[j].Reason
	})
	return dedupeSlice(values, func(left, right analysis.CapabilityStatus) bool { return left == right })
}

func canonicalIssues(values []*Issue) []*Issue {
	for _, issue := range values {
		if issue == nil {
			continue
		}
		if issue.Table != "" {
			for _, suggestion := range issue.Suggestions {
				if suggestion != nil && suggestion.Target == nil {
					suggestion.Target = &analysis.RelationRef{Schema: issue.Schema, Relation: issue.Table}
				}
			}
		}
		sort.SliceStable(issue.Suggestions, func(i, j int) bool {
			return suggestionKey(issue.Suggestions[i]) < suggestionKey(issue.Suggestions[j])
		})
	}
	sort.SliceStable(values, func(i, j int) bool {
		return issueKey(values[i]) < issueKey(values[j])
	})
	write := 0
	lastKey := ""
	for _, issue := range values {
		key := issueKey(issue)
		if issue == nil || (write > 0 && key == lastKey) {
			continue
		}
		values[write] = issue
		write++
		lastKey = key
	}
	return values[:write]
}

func issueKey(issue *Issue) string {
	if issue == nil {
		return ""
	}
	start := 0
	end := 0
	if issue.Location != nil {
		start = issue.Location.StartOffset
		end = issue.Location.EndOffset
	}
	key := sortableInt(start) + "\x00" + sortableInt(end) + "\x00" + issue.Rule + "\x00" + issue.Type + "\x00" + issue.Schema + "\x00" + issue.Table + "\x00" + issue.Column + "\x00" + issue.Clause
	if scope := IssueScopeIdentity(issue.Targets); scope != "" {
		key += "\x00" + scope
	}
	return key
}

func suggestionKey(suggestion *Suggestion) string {
	if suggestion == nil {
		return ""
	}
	target := ""
	if suggestion.Target != nil {
		target = suggestion.Target.Schema + "\x00" + suggestion.Target.Relation
	}
	action := ""
	if suggestion.Action != nil {
		action = string(suggestion.Action.Type) + "\x00" + suggestion.Action.SQL + "\x00" + suggestion.Action.Explanation
	}
	return suggestion.ID + "\x00" + string(suggestion.Type) + "\x00" + target + "\x00" + suggestion.Summary + "\x00" + suggestion.Reason + "\x00" + action
}

func sortableInt(value int) string {
	const offset = uint64(1) << 63
	unsigned := uint64(int64(value)) + offset
	const digits = "0123456789abcdef"
	var result [16]byte
	for i := len(result) - 1; i >= 0; i-- {
		result[i] = digits[unsigned&0xf]
		unsigned >>= 4
	}
	return string(result[:])
}

func canonicalRelations(values []analysis.RelationRef) []analysis.RelationRef {
	sort.SliceStable(values, func(i, j int) bool {
		if values[i].Schema != values[j].Schema {
			return values[i].Schema < values[j].Schema
		}
		return values[i].Relation < values[j].Relation
	})
	return dedupeSlice(values, func(left, right analysis.RelationRef) bool { return left == right })
}

func canonicalStrings(values []string) []string {
	sort.Strings(values)
	return dedupeSlice(values, func(left, right string) bool { return left == right })
}

func canonicalDiagnostics(values []analysis.Diagnostic) []analysis.Diagnostic {
	sort.SliceStable(values, func(i, j int) bool {
		return diagnosticKey(values[i]) < diagnosticKey(values[j])
	})
	return dedupeSlice(values, func(left, right analysis.Diagnostic) bool { return left == right })
}

func diagnosticKey(value analysis.Diagnostic) string {
	return string(value.Code) + "\x00" + string(value.Stage) + "\x00" + value.Feature + "\x00" + value.Message
}

func canonicalNativeExplain(summary *analysis.NativeExplainSummary) {
	if summary == nil {
		return
	}
	sort.SliceStable(summary.Relations, func(i, j int) bool {
		left := summary.Relations[i]
		right := summary.Relations[j]
		leftKey := left.Schema + "\x00" + left.Relation + "\x00" + left.Alias + "\x00" + left.NativeMethod + "\x00" + left.IndexUsed
		rightKey := right.Schema + "\x00" + right.Relation + "\x00" + right.Alias + "\x00" + right.NativeMethod + "\x00" + right.IndexUsed
		return leftKey < rightKey
	})
	summary.Limitations = canonicalDiagnostics(summary.Limitations)
}

func canonicalWhatIf(evaluation *analysis.WhatIfEvaluation) {
	if evaluation == nil {
		return
	}
	for i := range evaluation.Candidates {
		evaluation.Candidates[i].SuggestionIDs = canonicalStrings(evaluation.Candidates[i].SuggestionIDs)
		evaluation.Candidates[i].UsedHypotheticalIndexes = canonicalStrings(evaluation.Candidates[i].UsedHypotheticalIndexes)
		evaluation.Candidates[i].UsedHypotheticalSuggestionIDs = canonicalStrings(evaluation.Candidates[i].UsedHypotheticalSuggestionIDs)
	}
	sort.SliceStable(evaluation.Candidates, func(i, j int) bool {
		left := evaluation.Candidates[i]
		right := evaluation.Candidates[j]
		if left.Status != right.Status {
			return left.Status < right.Status
		}
		if left.Estimate != nil && right.Estimate != nil && left.Estimate.Cost != right.Estimate.Cost {
			return left.Estimate.Cost < right.Estimate.Cost
		}
		return left.ID < right.ID
	})
	evaluation.SelectedSuggestions = canonicalStrings(evaluation.SelectedSuggestions)
	evaluation.Warnings = canonicalDiagnostics(evaluation.Warnings)
	evaluation.Unsupported = canonicalDiagnostics(evaluation.Unsupported)
}

func dedupeSlice[T any](values []T, equal func(T, T) bool) []T {
	if len(values) < 2 {
		return values
	}
	write := 1
	for read := 1; read < len(values); read++ {
		if equal(values[write-1], values[read]) {
			continue
		}
		values[write] = values[read]
		write++
	}
	return values[:write]
}
