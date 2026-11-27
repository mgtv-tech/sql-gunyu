package postgresql

import (
	"sort"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisinput"
	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

// buildReport separates engine computation facts from the versioned public API.
// Unrecorded structured actions remain advisory in the shared projector.
func (agent *AnalysisAgent) buildReport(facts *analysis.Result, mode string, options analysis.RequestOptions) *analysis.AnalyzeResult {
	input := &analysisinput.Result{
		SQL: facts.SQL, Engine: facts.Engine, EngineVersion: facts.EngineVersion,
		Language: facts.Language, Database: facts.Database, DefaultSchema: facts.DefaultSchema, Profile: facts.Profile,
		Capabilities: facts.Capabilities, Status: facts.Status,
		NativeExplain: facts.NativeExplain, WhatIf: facts.WhatIf, LogicalRewrites: facts.LogicalRewrites,
		TablesAnalyzed: facts.TablesAnalyzed, Warnings: facts.Warnings, Unsupported: facts.Unsupported,
	}
	var recordedTables []analysis.TableSnapshot
	if facts.Recording != nil {
		// Reuse the public deep-copy contract: report canonicalization must not
		// mutate the collector snapshot or caller-owned recording slices.
		recordedTables = (&analysis.AnalyzeResult{Tables: facts.Recording.Tables}).Clone().Tables
		input.TablesAnalyzed = append([]analysis.RelationRef(nil), input.TablesAnalyzed...)
		for _, table := range recordedTables {
			input.TablesAnalyzed = append(input.TablesAnalyzed, analysis.RelationRef{Schema: table.Identity.Schema, Relation: table.Identity.Name})
		}
	}
	byID := make(map[string]*analysis.Issue, len(facts.Issues))
	legacySuggestions := make(map[*analysisinput.Suggestion]*analysis.Suggestion)
	for _, issue := range facts.Issues {
		if issue == nil {
			continue
		}
		converted := &analysisinput.Issue{
			Rule: issue.Rule, Source: issue.Source, Category: issue.Category, Type: issue.Type,
			Severity: issue.Severity, Clause: issue.Clause, Schema: issue.Schema, Table: issue.Table,
			Column: issue.Column, Location: issue.Location, Description: issue.Description.Text,
			DescriptionRef: issue.DescriptionRef,
			Targets:        analysisinput.CopyIssueTargets(issue.Targets), Evidence: append([]analysis.EvidenceRef(nil), issue.Evidence...),
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil {
				continue
			}
			s := &analysisinput.Suggestion{
				ID: suggestion.ID, Type: suggestion.Type, Priority: suggestion.Priority,
				Summary: suggestion.Summary, Reason: suggestion.Reason, Target: suggestion.Target,
				SummaryRef: suggestion.SummaryRef, ReasonRef: suggestion.ReasonRef,
			}
			if action := suggestion.Action; action != nil {
				s.Action = &analysisinput.Action{Type: action.Type, SQL: action.SQL, Explanation: action.Explanation, ExplanationRef: action.ExplanationRef}
			}
			converted.Suggestions = append(converted.Suggestions, s)
			legacySuggestions[s] = suggestion
		}
		input.Issues = append(input.Issues, converted)
		byID[analysisreport.IssueID(converted)] = issue
	}
	input.Canonicalize()
	for _, converted := range input.Issues {
		id := analysisreport.IssueID(converted)
		legacy := *byID[id]
		legacy.Suggestions = nil
		for _, suggestion := range analysisreport.CanonicalSuggestions(id, converted.Suggestions) {
			legacy.Suggestions = append(legacy.Suggestions, legacySuggestions[suggestion])
		}
		byID[id] = &legacy
	}
	var catalog *sqli18n.Catalog
	if agent != nil {
		catalog = agent.catalog
	}
	report := analysisreport.Build(input, mode, options, catalog)
	// A static unqualified source remains useful syntax evidence without a
	// default schema. Preserve its unknown namespace instead of inventing one.
	if mode == "STATIC" {
		for _, relation := range input.TablesAnalyzed {
			if relation.Schema == "" && relation.Relation != "" {
				report.Tables = append(report.Tables, analysisreport.UncollectedTable(analysis.EnginePostgreSQL, "", relation.Relation))
			}
		}
	}
	applyPostgreSQLIndexRecording(report, input, facts.Recording, agent.catalog)
	diagnostics := append(append([]analysis.Diagnostic(nil), facts.Warnings...), facts.Unsupported...)
	if facts.WhatIf != nil {
		diagnostics = append(diagnostics, facts.WhatIf.Warnings...)
		diagnostics = append(diagnostics, facts.WhatIf.Unsupported...)
	}
	// Preserve each missing-statistics relation with a controlled template;
	// raw diagnostic messages may contain private driver details.
	notices := report.Assessment.Limitations[:0]
	for _, notice := range report.Assessment.Limitations {
		if notice.Code != string(analysis.DiagnosticStatisticsMissing) {
			notices = append(notices, notice)
		}
	}
	report.Assessment.Limitations = notices
	for _, diagnostic := range diagnostics {
		if diagnostic.Code != analysis.DiagnosticStatisticsMissing {
			continue
		}
		ref := analysis.MessageRef{ID: statisticsMissingMessage.ID, Default: statisticsMissingMessage.Other,
			Args: map[string]any{"Relation": diagnostic.Feature, "stage": string(diagnostic.Stage), "feature": diagnostic.Feature}}
		report.Assessment.Limitations = append(report.Assessment.Limitations, analysis.Notice{
			ID: analysis.SemanticID("notice", string(diagnostic.Code), diagnostic.Feature), Code: string(diagnostic.Code),
			Message: analysis.Message{Ref: ref, Text: analysisreport.Render(catalog, input.Language, ref)},
		})
	}
	for i := range report.Assessment.Limitations {
		notice := &report.Assessment.Limitations[i]
		if notice.Code == string(analysis.DiagnosticStatisticsMissing) {
			continue
		}
		for _, diagnostic := range diagnostics {
			if notice.Code == string(diagnostic.Code) {
				notice.Message.Ref.Args = map[string]any{"stage": string(diagnostic.Stage), "feature": diagnostic.Feature}
				break
			}
		}
	}
	for _, issue := range report.Issues {
		old := byID[issue.ID]
		if old == nil {
			continue
		}
		if old.Title.Ref.ID != "" || old.Title.Text != "" {
			isolated := (&analysis.AnalyzeResult{Issues: []*analysis.Issue{{Title: old.Title}}}).Clone()
			issue.Title = isolated.Issues[0].Title
		}
		issue.Type, issue.Clause = old.Type, old.Clause
		issue.Schema, issue.Table, issue.Column = old.Schema, old.Table, old.Column
		// Preserve legacy guidance, but never release SQL without recorded actions.
		for _, suggestion := range old.Suggestions {
			if suggestion != nil {
				copy := *suggestion
				copy.Action = nil
				issue.Suggestions = append(issue.Suggestions, &copy)
			}
		}
		// Legacy suggestions contain mutable targets and message argument maps.
		// Reuse the public snapshot clone without copying unrelated plan facts.
		if len(issue.Suggestions) > 0 {
			isolated := (&analysis.AnalyzeResult{Issues: []*analysis.Issue{{Suggestions: issue.Suggestions}}}).Clone()
			issue.Suggestions = isolated.Issues[0].Suggestions
		}
		sort.SliceStable(issue.Suggestions, func(i, j int) bool {
			a, b := issue.Suggestions[i], issue.Suggestions[j]
			if a.Priority != b.Priority {
				return a.Priority > b.Priority
			}
			if a.Summary != b.Summary {
				return a.Summary < b.Summary
			}
			if a.Reason != b.Reason {
				return a.Reason < b.Reason
			}
			return a.ID < b.ID
		})
	}
	if len(recordedTables) > 0 {
		byIdentity := make(map[analysis.RelationRef]analysis.TableSnapshot, len(recordedTables))
		for _, table := range recordedTables {
			byIdentity[analysis.RelationRef{Schema: table.Identity.Schema, Relation: table.Identity.Name}] = table
		}
		for i, table := range report.Tables {
			if snapshot, ok := byIdentity[analysis.RelationRef{Schema: table.Identity.Schema, Relation: table.Identity.Name}]; ok {
				snapshot.ID = table.ID
				report.Tables[i] = snapshot
			}
		}
		report.Canonicalize()
	}
	applyPostgreSQLNativeRecording(report, facts.Recording)
	return report
}
