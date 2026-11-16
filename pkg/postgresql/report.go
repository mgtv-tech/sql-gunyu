package postgresql

import (
	"git.imgo.tv/ft/sql-gunyu/internal/analysisinput"
	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
)

// buildReport separates engine computation facts from the versioned public API.
// Unrecorded structured actions remain advisory in the shared projector.
func (agent *AnalysisAgent) buildReport(facts *analysis.Result, mode string, options analysis.RequestOptions) *analysis.AnalyzeResult {
	input := &analysisinput.Result{
		SQL: facts.SQL, Engine: facts.Engine, EngineVersion: facts.EngineVersion,
		Language: facts.Language, Database: facts.Database, Profile: facts.Profile,
		Capabilities: facts.Capabilities, Status: facts.Status,
		NativeExplain: facts.NativeExplain, WhatIf: facts.WhatIf, LogicalRewrites: facts.LogicalRewrites,
		TablesAnalyzed: facts.TablesAnalyzed, Warnings: facts.Warnings, Unsupported: facts.Unsupported,
	}
	byID := make(map[string]*analysis.Issue, len(facts.Issues))
	for _, issue := range facts.Issues {
		if issue == nil {
			continue
		}
		converted := &analysisinput.Issue{
			Rule: issue.Rule, Source: issue.Source, Category: issue.Category, Type: issue.Type,
			Severity: issue.Severity, Clause: issue.Clause, Schema: issue.Schema, Table: issue.Table,
			Column: issue.Column, Location: issue.Location, Description: issue.Description.Text,
			DescriptionRef: issue.DescriptionRef,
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
		}
		input.Issues = append(input.Issues, converted)
		byID[analysisreport.IssueID(converted)] = issue
	}
	input.Canonicalize()
	var catalog *sqli18n.Catalog
	if agent != nil {
		catalog = agent.catalog
	}
	report := analysisreport.Build(input, mode, options, catalog)
	applyPostgreSQLIndexRecording(report, input, facts.Recording)
	diagnostics := append(append([]analysis.Diagnostic(nil), facts.Warnings...), facts.Unsupported...)
	for i := range report.Assessment.Limitations {
		notice := &report.Assessment.Limitations[i]
		if notice.Code == string(analysis.DiagnosticHypoPGUnavailable) {
			notice.Message = analysisreport.Message(catalog, facts.Language, notice.Message.Ref.ID, hypoPGUnavailableText, nil)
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
	}
	return report
}
