package mysql

import (
	"encoding/json"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
)

// ToAnalysisResult converts the MySQL-private result into the stable
// engine-neutral contract without flattening physical relation identities.
func ToAnalysisResult(result *optimizer.OptimizeResult) *analysis.AnalyzeResult {
	if result == nil {
		return nil
	}
	converted := &analysis.AnalyzeResult{
		SQL:      result.SQL,
		Engine:   analysis.EngineMySQL,
		Database: result.Database,
		Profile: analysis.VersionProfile{
			ID: "mysql/agent/v1", CostModelRevision: "mysql-internal-v2",
		},
		Status:      toPublicAnalysisStatus(result.Status),
		Issues:      make([]*analysis.Issue, 0, len(result.Issues)),
		Warnings:    toPublicDiagnostics(result.Warnings, false),
		Unsupported: toPublicDiagnostics(result.Unsupported, true),
	}
	for _, ref := range result.TablesAnalyzed {
		converted.TablesAnalyzed = append(converted.TablesAnalyzed, analysis.RelationRef{
			Schema: ref.Database, Relation: ref.Table,
		})
	}
	for _, issue := range result.Issues {
		if issue != nil {
			converted.Issues = append(converted.Issues, toPublicIssue(issue))
		}
	}
	converted.NativeExplain = toPublicNativeExplain(result.NativeExplain)
	converted.WhatIf = toPublicWhatIf(result.WhatIf)
	if converted.NativeExplain != nil {
		converted.EngineVersion = converted.NativeExplain.EngineVersion
	}
	converted.Canonicalize()
	return converted
}

func toPublicAnalysisStatus(status optimizer.AnalysisStatus) analysis.AnalysisStatus {
	switch status {
	case optimizer.AnalysisStatusPartial:
		return analysis.AnalysisStatusPartial
	case optimizer.AnalysisStatusUnsupported:
		return analysis.AnalysisStatusUnsupported
	default:
		return analysis.AnalysisStatusComplete
	}
}

func toPublicDiagnostics(values []optimizer.Diagnostic, unsupported bool) []analysis.Diagnostic {
	out := make([]analysis.Diagnostic, 0, len(values))
	for _, value := range values {
		feature := value.Table
		if value.Database != "" {
			feature = value.Database + "." + value.Table
		}
		code := analysis.DiagnosticNotEvaluablePlan
		stage := analysis.StageExplain
		switch value.Code {
		case "METADATA_UNAVAILABLE":
			code, stage = analysis.DiagnosticMetadataUnavailable, analysis.StageMetadata
		case "DATABASE_UNRESOLVED":
			code, stage = analysis.DiagnosticMetadataUnavailable, analysis.StageBind
		case "EXPLAIN_RELATION_AMBIGUOUS", "EXPLAIN_RELATION_MISSING":
			code, stage = analysis.DiagnosticNotEvaluablePlan, analysis.StageExplain
		default:
			if !unsupported {
				code, stage = analysis.DiagnosticUnsafeRecommendation, analysis.StageRule
			}
		}
		out = append(out, analysis.Diagnostic{Code: code, Stage: stage, Feature: feature, Message: value.Message})
	}
	return out
}

func toPublicIssue(issue *optimizer.Issue) *analysis.Issue {
	converted := &analysis.Issue{
		Rule: issue.Rule, Source: analysis.IssueSource(issue.Source),
		Category: string(issue.Category), Type: string(issue.Type),
		Severity: toPublicSeverity(issue.Severity), Clause: issue.Clause,
		Schema: issue.Database, Table: issue.Table, Description: issue.Message,
	}
	if len(issue.Columns) > 0 {
		converted.Column = issue.Columns[0]
	}
	if issue.StartOffset != 0 || issue.EndOffset != 0 || issue.StartLine != 0 || issue.StartColumn != 0 {
		converted.Location = &analysis.Location{
			StartOffset: issue.StartOffset, EndOffset: issue.EndOffset,
			Line: issue.StartLine, Column: issue.StartColumn,
		}
	}
	for _, suggestion := range issue.Suggestions {
		if suggestion != nil {
			converted.Suggestions = append(converted.Suggestions, toPublicSuggestion(suggestion, issue))
		}
	}
	return converted
}

func toPublicSeverity(severity optimizer.Severity) analysis.Severity {
	switch {
	case severity >= optimizer.SeverityCritical:
		return analysis.SeverityCritical
	case severity >= optimizer.SeverityWarning:
		return analysis.SeverityWarning
	default:
		return analysis.SeverityInfo
	}
}

func toPublicSuggestion(suggestion *optimizer.Suggestion, issue *optimizer.Issue) *analysis.Suggestion {
	typeName := analysis.SuggestionRewrite
	if suggestion.Index != nil || suggestion.HasIndexAction() {
		typeName = analysis.SuggestionIndex
	}
	converted := &analysis.Suggestion{
		ID: suggestion.ID, Type: typeName, Summary: suggestion.Message,
		Reason: suggestion.Reason,
	}
	database := suggestion.Database
	table := suggestion.Table
	if database == "" {
		database = issue.Database
	}
	if table == "" {
		table = issue.Table
	}
	if table != "" {
		converted.Target = &analysis.RelationRef{Schema: database, Relation: table}
	}
	if len(suggestion.Actions) == 1 && suggestion.Actions[0] != nil {
		action := suggestion.Actions[0]
		converted.Action = &analysis.Action{
			Type: analysis.ActionSQL, SQL: action.SQL, Explanation: action.Message,
		}
	}
	return converted
}

func toPublicNativeExplain(native *optimizer.NativeExplainBaseline) *analysis.NativeExplainSummary {
	if native == nil {
		return nil
	}
	converted := &analysis.NativeExplainSummary{
		Engine: analysis.EngineMySQL, EngineVersion: native.EngineVersion,
		TotalCost: native.QueryCost,
	}
	for _, access := range native.Accesses {
		mapped := access.BindingStatus == string(explain.ExplainRelationMapped) ||
			(access.BindingStatus == "" && access.PhysicalTable != "")
		if !mapped || access.PhysicalTable == "" {
			converted.Limitations = append(converted.Limitations, analysis.Diagnostic{
				Code: analysis.DiagnosticNotEvaluablePlan, Stage: analysis.StageExplain,
				Feature: access.Table, Message: "native access has no unique physical relation binding",
			})
			continue
		}
		relationName := access.PhysicalTable
		estimatedRows := access.OutputRows
		if estimatedRows <= 0 {
			estimatedRows = access.RowsExamined
		}
		converted.Relations = append(converted.Relations, analysis.NativeRelationAccess{
			Schema: access.Database, Relation: relationName, Alias: access.Alias,
			NativeMethod: access.AccessMethod, IndexUsed: access.IndexUsed,
			EstimatedRows: estimatedRows,
		})
		if access.OutputRows > converted.EstimatedRows {
			converted.EstimatedRows = access.OutputRows
		}
	}
	return converted
}

func toPublicWhatIf(evaluation *optimizer.WhatIfEvaluation) *analysis.WhatIfEvaluation {
	if evaluation == nil {
		return nil
	}
	status := analysis.WhatIfComplete
	if strings.HasPrefix(string(evaluation.Status), "NOT_EVALUABLE_") {
		status = analysis.WhatIfNotEvaluable
	}
	confidence := analysis.ConfidenceLow
	if evaluation.Confidence >= 0.8 {
		confidence = analysis.ConfidenceHigh
	} else if evaluation.Confidence >= 0.5 {
		confidence = analysis.ConfidenceMedium
	}
	converted := &analysis.WhatIfEvaluation{
		Status: status, Scope: analysis.CostScopeWholeQuery,
		Provider: analysis.CostProviderMySQLInternal,
		ModelIdentity: analysis.CostModelIdentity{
			Engine: analysis.EngineMySQL, Provider: analysis.CostProviderMySQLInternal,
			Revision: evaluation.Model.Version, Unit: evaluation.Model.Unit,
		},
		Confidence:          confidence,
		SelectedSuggestions: append([]string(nil), evaluation.SelectedSuggestions...),
	}
	if status != analysis.WhatIfNotEvaluable {
		converted.Baseline = &analysis.CostEstimate{
			Cost: evaluation.Baseline.TotalCost, OutputRows: float64(evaluation.Baseline.OutputRows), Confidence: confidence,
		}
		converted.CostRatio = evaluation.Change.CostRatio
		converted.CostReductionPercent = evaluation.Change.CostReductionPercent
		converted.Candidates = []analysis.CandidateCost{{
			ID: "selected", Design: strings.Join(evaluation.UsedSuggestedIndexes, ","),
			Estimate: &analysis.CostEstimate{
				Cost: evaluation.Candidate.TotalCost, OutputRows: float64(evaluation.Candidate.OutputRows), Confidence: confidence,
			},
			CostRatio:            evaluation.Change.CostRatio,
			CostReductionPercent: evaluation.Change.CostReductionPercent,
			Status:               status, SuggestionIDs: append([]string(nil), evaluation.SelectedSuggestions...),
		}}
	} else {
		converted.Unsupported = append(converted.Unsupported, analysis.Diagnostic{
			Code: analysis.DiagnosticNotEvaluablePlan, Stage: analysis.StageCost,
			Feature: string(evaluation.Status), Message: "MySQL what-if evaluation is not evaluable: " + string(evaluation.Status),
		})
	}
	for _, warning := range evaluation.Warnings {
		converted.Warnings = append(converted.Warnings, analysis.Diagnostic{
			Code: analysis.DiagnosticCostEstimateOnly, Stage: analysis.StageCost, Message: warning,
		})
	}
	for _, unsupported := range evaluation.Unsupported {
		converted.Unsupported = append(converted.Unsupported, analysis.Diagnostic{
			Code: analysis.DiagnosticNotEvaluablePlan, Stage: analysis.StageCost, Message: unsupported,
		})
	}
	return converted
}

func TestToAnalysisResultKeepsSameTableAcrossDatabasesDistinct(t *testing.T) {
	private := &optimizer.OptimizeResult{
		SQL:      "SELECT a.id FROM db_a.users a JOIN db_b.users b ON a.id = b.id",
		Database: "db_a",
		Status:   optimizer.AnalysisStatusComplete,
		TablesAnalyzed: []optimizer.RelationRef{
			{Database: "db_a", Table: "users"},
			{Database: "db_b", Table: "users"},
		},
		Issues: []*optimizer.Issue{
			{
				Rule: "MYSQL.SELECT_STAR", Source: optimizer.SourceAST, Type: optimizer.IssueSelectStar,
				Severity: optimizer.SeverityWarning, Database: "db_a", Table: "users",
				Message: "select star on db_a.users",
				Suggestions: []*optimizer.Suggestion{{
					ID: "idx_db_a_users_id", Database: "db_a", Table: "users", Message: "index db_a.users",
					Index:   &optimizer.IndexSpec{Schema: "db_a", Table: "users", Name: "idx_id", KeyParts: []optimizer.IndexKeyPart{{Column: "id"}}},
					Actions: []*optimizer.SugAction{{Type: optimizer.SugCreateIndex, SQL: "CREATE INDEX idx_id ON `db_a`.`users` (id)"}},
				}},
			},
			{
				Rule: "MYSQL.SELECT_STAR", Source: optimizer.SourceAST, Type: optimizer.IssueSelectStar,
				Severity: optimizer.SeverityWarning, Database: "db_b", Table: "users",
				Message: "select star on db_b.users",
				Suggestions: []*optimizer.Suggestion{{
					ID: "idx_db_b_users_id", Database: "db_b", Table: "users", Message: "index db_b.users",
					Index:   &optimizer.IndexSpec{Schema: "db_b", Table: "users", Name: "idx_id", KeyParts: []optimizer.IndexKeyPart{{Column: "id"}}},
					Actions: []*optimizer.SugAction{{Type: optimizer.SugCreateIndex, SQL: "CREATE INDEX idx_id ON `db_b`.`users` (id)"}},
				}},
			},
		},
		NativeExplain: &optimizer.NativeExplainBaseline{
			Engine: "MYSQL", EngineVersion: "8.0.36", QueryCost: 12,
			Accesses: []optimizer.NativeAccessSnapshot{
				{Table: "a", Database: "db_a", PhysicalTable: "users", Alias: "a", BindingStatus: "MAPPED", AccessMethod: "ALL", RowsExamined: 10, OutputRows: 10},
				{Table: "b", Database: "db_b", PhysicalTable: "users", Alias: "b", BindingStatus: "MAPPED", AccessMethod: "ref", IndexUsed: "PRIMARY", RowsExamined: 1, OutputRows: 1},
			},
		},
		WhatIf: &optimizer.WhatIfEvaluation{
			Status:               optimizer.StatusEvaluatedImproved,
			Scope:                optimizer.ScopeWholeQuery,
			Confidence:           0.9,
			Model:                optimizer.CostModelIdentity{Name: "SQL_GUNYU_INTERNAL", Version: "mysql-internal-1", Unit: "INTERNAL_COST_UNIT"},
			Baseline:             optimizer.ModelPlanEstimate{TotalCost: 100, OutputRows: 10},
			Candidate:            optimizer.ModelPlanEstimate{TotalCost: 40, OutputRows: 10},
			Change:               optimizer.PredictedChange{CostRatio: 0.4, CostReductionPercent: 60},
			SelectedSuggestions:  []string{"idx_db_a_users_id", "idx_db_b_users_id"},
			UsedSuggestedIndexes: []string{"db_a.users.idx_id", "db_b.users.idx_id"},
			CandidateIndexes: []optimizer.WhatIfCandidateIndex{
				{SuggestionID: "idx_db_a_users_id", Database: "db_a", Table: "users", Name: "idx_id", Columns: []string{"id"}},
				{SuggestionID: "idx_db_b_users_id", Database: "db_b", Table: "users", Name: "idx_id", Columns: []string{"id"}},
			},
		},
	}

	got := ToAnalysisResult(private)
	if got == nil {
		t.Fatal("ToAnalysisResult returned nil")
	}
	if got.Engine != analysis.EngineMySQL || got.Database != "db_a" {
		t.Fatalf("engine/database = %s/%s", got.Engine, got.Database)
	}

	wantTables := map[analysis.RelationRef]bool{
		{Schema: "db_a", Relation: "users"}: true,
		{Schema: "db_b", Relation: "users"}: true,
	}
	if len(got.TablesAnalyzed) != 2 {
		t.Fatalf("TablesAnalyzed=%#v, want 2 unmerged relations", got.TablesAnalyzed)
	}
	for _, ref := range got.TablesAnalyzed {
		if !wantTables[ref] {
			t.Fatalf("unexpected TablesAnalyzed entry %#v", ref)
		}
		delete(wantTables, ref)
	}
	if len(wantTables) != 0 {
		t.Fatalf("missing TablesAnalyzed entries %#v", wantTables)
	}

	if len(got.Issues) != 2 {
		t.Fatalf("Issues=%d, want 2 (db_a.users and db_b.users must not merge)", len(got.Issues))
	}
	issueBySchema := map[string]*analysis.Issue{}
	for _, issue := range got.Issues {
		if issue.Schema == "" || issue.Table != "users" {
			t.Fatalf("issue identity flattened: %#v", issue)
		}
		issueBySchema[issue.Schema] = issue
	}
	for _, schema := range []string{"db_a", "db_b"} {
		issue := issueBySchema[schema]
		if issue == nil {
			t.Fatalf("missing issue for %s.users", schema)
		}
		if len(issue.Suggestions) != 1 || issue.Suggestions[0].Target == nil {
			t.Fatalf("%s suggestion target missing: %#v", schema, issue.Suggestions)
		}
		if issue.Suggestions[0].Type != analysis.SuggestionIndex {
			t.Fatalf("%s suggestion Type = %s, want INDEX from Index/Actions", schema, issue.Suggestions[0].Type)
		}
		wantTarget := analysis.RelationRef{Schema: schema, Relation: "users"}
		if *issue.Suggestions[0].Target != wantTarget {
			t.Fatalf("%s Target=%#v, want %#v", schema, issue.Suggestions[0].Target, wantTarget)
		}
		if issue.Suggestions[0].Action == nil || !strings.Contains(issue.Suggestions[0].Action.SQL, "`"+schema+"`.`users`") {
			t.Fatalf("%s suggestion SQL lost database: %#v", schema, issue.Suggestions[0].Action)
		}
	}

	if got.NativeExplain == nil || len(got.NativeExplain.Relations) != 2 {
		t.Fatalf("NativeExplain.Relations=%#v, want both mapped users", got.NativeExplain)
	}
	relBySchema := map[string]analysis.NativeRelationAccess{}
	for _, rel := range got.NativeExplain.Relations {
		relBySchema[rel.Schema] = rel
	}
	if relBySchema["db_a"].Relation != "users" || relBySchema["db_a"].Alias != "a" || relBySchema["db_a"].NativeMethod != "ALL" {
		t.Fatalf("db_a native relation = %#v", relBySchema["db_a"])
	}
	if relBySchema["db_b"].Relation != "users" || relBySchema["db_b"].Alias != "b" || relBySchema["db_b"].IndexUsed != "PRIMARY" {
		t.Fatalf("db_b native relation = %#v", relBySchema["db_b"])
	}

	if got.WhatIf == nil {
		t.Fatal("WhatIf is nil")
	}
	if got.WhatIf.Provider != analysis.CostProviderMySQLInternal {
		t.Fatalf("WhatIf.Provider = %s", got.WhatIf.Provider)
	}
	id := got.WhatIf.ModelIdentity
	if id.Engine != analysis.EngineMySQL || id.Provider != analysis.CostProviderMySQLInternal {
		t.Fatalf("ModelIdentity engine/provider = %+v", id)
	}
	if id.Revision != "mysql-internal-1" || id.Unit != "INTERNAL_COST_UNIT" {
		t.Fatalf("ModelIdentity revision/unit = %+v, must keep private model identity", id)
	}
	if got.WhatIf.Status != analysis.WhatIfComplete {
		t.Fatalf("WhatIf.Status = %s", got.WhatIf.Status)
	}
	if len(got.WhatIf.Candidates) != 1 {
		t.Fatalf("Candidates=%#v", got.WhatIf.Candidates)
	}
	design := got.WhatIf.Candidates[0].Design
	if !strings.Contains(design, "db_a.users.idx_id") || !strings.Contains(design, "db_b.users.idx_id") {
		t.Fatalf("candidate Design flattened identities: %q", design)
	}

	payload, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), `"tables_analyzed":["users"]`) {
		t.Fatalf("public TablesAnalyzed collapsed to bare names: %s", payload)
	}
}

func TestToAnalysisResultUnmappedAndAmbiguousAccessDoNotFabricateRelations(t *testing.T) {
	private := &optimizer.OptimizeResult{
		NativeExplain: &optimizer.NativeExplainBaseline{
			Engine: "MYSQL", QueryCost: 9,
			Accesses: []optimizer.NativeAccessSnapshot{
				{Table: "users", Database: "db_a", PhysicalTable: "users", Alias: "u", BindingStatus: "MAPPED", AccessMethod: "ref", RowsExamined: 1, OutputRows: 1},
				{Table: "orphan", BindingStatus: "UNMAPPED", AccessMethod: "ALL", RowsExamined: 100},
				{Table: "users", Database: "db_b", PhysicalTable: "users", BindingStatus: "AMBIGUOUS", AccessMethod: "ALL", RowsExamined: 99},
			},
		},
	}
	got := ToAnalysisResult(private)
	if got == nil || got.NativeExplain == nil {
		t.Fatal("NativeExplain missing")
	}
	if len(got.NativeExplain.Relations) != 1 {
		t.Fatalf("Relations=%#v, want only the MAPPED access", got.NativeExplain.Relations)
	}
	rel := got.NativeExplain.Relations[0]
	if rel.Schema != "db_a" || rel.Relation != "users" || rel.Alias != "u" {
		t.Fatalf("mapped relation = %#v", rel)
	}
	if len(got.NativeExplain.Limitations) < 2 {
		t.Fatalf("UNMAPPED/AMBIGUOUS must become Limitations, got %#v", got.NativeExplain.Limitations)
	}
	saw := map[string]bool{}
	for _, lim := range got.NativeExplain.Limitations {
		if lim.Code != analysis.DiagnosticNotEvaluablePlan || lim.Stage != analysis.StageExplain {
			t.Fatalf("limitation = %#v, want NOT_EVALUABLE_PLAN/EXPLAIN", lim)
		}
		saw[lim.Feature] = true
	}
	if !saw["orphan"] || !saw["users"] {
		t.Fatalf("UNMAPPED/AMBIGUOUS features missing: %#v", got.NativeExplain.Limitations)
	}
	payload, err := json.Marshal(got.NativeExplain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(payload), `"relation":"users"`) != 1 {
		t.Fatalf("ambiguous/unmapped access fabricated extra relations: %s", payload)
	}
}

func TestToAnalysisResultNotEvaluableClearsBaselineAndKeepsPrivateStatus(t *testing.T) {
	private := &optimizer.OptimizeResult{
		WhatIf: &optimizer.WhatIfEvaluation{
			Status:     optimizer.StatusNotEvaluableStats,
			Scope:      optimizer.ScopeWholeQuery,
			Confidence: 0.2,
			Model:      optimizer.CostModelIdentity{Name: "SQL_GUNYU_INTERNAL", Version: "mysql-internal-1", Unit: "INTERNAL_COST_UNIT"},
			Baseline:   optimizer.ModelPlanEstimate{TotalCost: 99, OutputRows: 10},
			Candidate:  optimizer.ModelPlanEstimate{TotalCost: 12, OutputRows: 10},
			Change:     optimizer.PredictedChange{CostRatio: 0.1, CostReductionPercent: 90},
		},
	}
	got := ToAnalysisResult(private)
	if got == nil || got.WhatIf == nil {
		t.Fatal("WhatIf missing")
	}
	if got.WhatIf.Status != analysis.WhatIfNotEvaluable {
		t.Fatalf("Status=%s, want NOT_EVALUABLE", got.WhatIf.Status)
	}
	if got.WhatIf.Baseline != nil {
		t.Fatalf("NOT_EVALUABLE Baseline must be nil, got %#v", got.WhatIf.Baseline)
	}
	if len(got.WhatIf.Candidates) != 0 {
		t.Fatalf("NOT_EVALUABLE Candidates must be empty, got %#v", got.WhatIf.Candidates)
	}
	found := false
	for _, item := range got.WhatIf.Unsupported {
		if item.Feature == string(optimizer.StatusNotEvaluableStats) &&
			strings.Contains(item.Message, string(optimizer.StatusNotEvaluableStats)) &&
			item.Code == analysis.DiagnosticNotEvaluablePlan &&
			item.Stage == analysis.StageCost {
			found = true
		}
	}
	if !found {
		t.Fatalf("private status reason missing: %#v", got.WhatIf.Unsupported)
	}
}

func TestToAnalysisResultMetadataUnavailableMapsPublicStageAndCode(t *testing.T) {
	private := &optimizer.OptimizeResult{
		Status: optimizer.AnalysisStatusPartial,
		Warnings: []optimizer.Diagnostic{{
			Code: "METADATA_UNAVAILABLE", Message: "full relation statistics or samples are unavailable",
			Database: "db_a", Table: "users",
		}},
	}
	got := ToAnalysisResult(private)
	if got == nil {
		t.Fatal("result is nil")
	}
	if got.Status != analysis.AnalysisStatusPartial {
		t.Fatalf("Status=%s, want PARTIAL", got.Status)
	}
	if len(got.Warnings) != 1 {
		t.Fatalf("Warnings=%#v", got.Warnings)
	}
	w := got.Warnings[0]
	if w.Code != analysis.DiagnosticMetadataUnavailable {
		t.Fatalf("Code=%s, want METADATA_UNAVAILABLE", w.Code)
	}
	if w.Stage != analysis.StageMetadata {
		t.Fatalf("Stage=%s, want METADATA", w.Stage)
	}
	if w.Feature != "db_a.users" {
		t.Fatalf("Feature=%q, want db_a.users", w.Feature)
	}
}
