package analysis

import "sort"

// Canonicalize sorts and deduplicates result slices for stable JSON output.
func (result *ExplainResult) Canonicalize() {
	if result == nil {
		return
	}
	result.Capabilities = canonicalCapabilities(result.Capabilities)
	result.Warnings = canonicalDiagnostics(result.Warnings)
	result.Unsupported = canonicalDiagnostics(result.Unsupported)
	canonicalNativeExplain(result.NativeExplain)
}

func canonicalCapabilities(values []CapabilityStatus) []CapabilityStatus {
	sort.SliceStable(values, func(i, j int) bool {
		if values[i].ID != values[j].ID {
			return values[i].ID < values[j].ID
		}
		if values[i].Status != values[j].Status {
			return values[i].Status < values[j].Status
		}
		return values[i].Reason < values[j].Reason
	})
	return dedupeSlice(values, func(left, right CapabilityStatus) bool { return left == right })
}

func canonicalWhatIf(evaluation *WhatIfEvaluation) {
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

func canonicalStrings(values []string) []string {
	sort.Strings(values)
	return dedupeSlice(values, func(left, right string) bool { return left == right })
}

func canonicalDiagnostics(values []Diagnostic) []Diagnostic {
	sort.SliceStable(values, func(i, j int) bool {
		return diagnosticKey(values[i]) < diagnosticKey(values[j])
	})
	return dedupeSlice(values, func(left, right Diagnostic) bool { return left == right })
}

func diagnosticKey(value Diagnostic) string {
	return string(value.Code) + "\x00" + string(value.Stage) + "\x00" + value.Feature + "\x00" + value.Message
}

func canonicalNativeExplain(summary *NativeExplainSummary) {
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

func canonicalRelations(values []RelationRef) []RelationRef {
	sort.SliceStable(values, func(i, j int) bool {
		if values[i].Schema != values[j].Schema {
			return values[i].Schema < values[j].Schema
		}
		return values[i].Relation < values[j].Relation
	})
	return dedupeSlice(values, func(left, right RelationRef) bool { return left == right })
}
