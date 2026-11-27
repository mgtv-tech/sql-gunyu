package mysql

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

func TestWithAgentConfigAcceptsOptimizerConfigPointer(t *testing.T) {
	config := optimizer.DefaultAgentConfig()
	config.DiagnosticPolicy.Severity.Overrides[string(optimizer.IssueSelectStar)] = analysis.SeverityCritical

	options := defaultOptions()
	WithAgentConfig(config)(options)
	config.DiagnosticPolicy.Severity.Overrides[string(optimizer.IssueSelectStar)] = analysis.SeverityInfo

	if got := options.agentConfig.DiagnosticPolicy.Severity.Overrides[string(optimizer.IssueSelectStar)]; got != analysis.SeverityCritical {
		t.Fatalf("override = %v, want the value captured when WithAgentConfig was called", got)
	}
}

func buildTestPublicReport(facts *optimizer.OptimizeResult) *analysis.AnalyzeResult {
	return optimizer.BuildPublicReport(facts, analysis.AnalysisContext{
		EngineVersion: "8.0.36", Mode: "CONNECTED",
		Profile: analysis.VersionProfile{ID: "mysql/8.0", Major: 8},
	}, analysis.RequestOptions{Language: "en"}, nil)
}

func TestToAnalysisResultKeepsSameTableAcrossDatabasesDistinct(t *testing.T) {
	facts := &optimizer.OptimizeResult{
		SQL: "SELECT a.id FROM db_a.users a JOIN db_b.users b ON a.id = b.id", Database: "db_a",
		Status: optimizer.AnalysisStatusComplete,
		TablesAnalyzed: []optimizer.RelationRef{
			{Database: "db_a", Table: "users"},
			{Database: "db_b", Table: "users"},
		},
		Issues: []*optimizer.Issue{
			{
				Rule: "MYSQL.SELECT_STAR", Source: optimizer.SourceAST, Type: optimizer.IssueSelectStar,
				Severity: analysis.SeverityWarning, Database: "db_a", Table: "users",
				Message: "select star on db_a.users",
				Suggestions: []*optimizer.Suggestion{{
					ID: "idx_db_a_users_id", Database: "db_a", Table: "users", Message: "index db_a.users",
					Index: &optimizer.IndexSpec{Schema: "db_a", Table: "users", Name: "idx_id", KeyParts: []optimizer.IndexKeyPart{{Column: "id"}}},
				}},
			},
			{
				Rule: "MYSQL.SELECT_STAR", Source: optimizer.SourceAST, Type: optimizer.IssueSelectStar,
				Severity: analysis.SeverityWarning, Database: "db_b", Table: "users",
				Message: "select star on db_b.users",
				Suggestions: []*optimizer.Suggestion{{
					ID: "idx_db_b_users_id", Database: "db_b", Table: "users", Message: "index db_b.users",
					Index: &optimizer.IndexSpec{Schema: "db_b", Table: "users", Name: "idx_id", KeyParts: []optimizer.IndexKeyPart{{Column: "id"}}},
				}},
			},
		},
		NativeExplain: &optimizer.NativeExplainBaseline{
			Engine: "MYSQL", EngineVersion: "8.0.36", QueryCost: float64Pointer(12),
			Accesses: []optimizer.NativeAccessSnapshot{
				{Table: "a", Database: "db_a", PhysicalTable: "users", Alias: "a", BindingStatus: "MAPPED", AccessMethod: "ALL", RowsExamined: 10, OutputRows: 10},
				{Table: "b", Database: "db_b", PhysicalTable: "users", Alias: "b", BindingStatus: "MAPPED", AccessMethod: "ref", IndexUsed: "PRIMARY", RowsExamined: 1, OutputRows: 1},
			},
		},
		WhatIf: &optimizer.WhatIfEvaluation{
			Status: optimizer.StatusEvaluatedImproved, Scope: optimizer.ScopeWholeQuery, Confidence: 0.9,
			Model:               optimizer.CostModelIdentity{Name: "SQL_GUNYU_INTERNAL", Version: "mysql-internal-1", Unit: "INTERNAL_COST_UNIT"},
			Baseline:            optimizer.ModelPlanEstimate{TotalCost: 100, OutputRows: 10},
			Candidate:           optimizer.ModelPlanEstimate{TotalCost: 40, OutputRows: 10},
			Change:              optimizer.PredictedChange{CostRatio: 0.4, CostReductionPercent: 60},
			SelectedSuggestions: []string{"idx_db_a_users_id", "idx_db_b_users_id"},
			CandidateIndexes: []optimizer.WhatIfCandidateIndex{
				{SuggestionID: "idx_db_a_users_id", Database: "db_a", Table: "users", Name: "idx_id", Columns: []string{"id"}},
				{SuggestionID: "idx_db_b_users_id", Database: "db_b", Table: "users", Name: "idx_id", Columns: []string{"id"}},
			},
		},
	}

	got := buildTestPublicReport(facts)
	if got == nil {
		t.Fatal("BuildPublicReport returned nil")
	}
	if got.Context.Engine != analysis.EngineMySQL || got.Context.Database != "db_a" {
		t.Fatalf("engine/database = %s/%s", got.Context.Engine, got.Context.Database)
	}

	tables := map[analysis.RelationRef]bool{}
	for _, table := range got.Tables {
		tables[analysis.RelationRef{Schema: table.Identity.Schema, Relation: table.Identity.Name}] = true
	}
	for _, want := range []analysis.RelationRef{{Schema: "db_a", Relation: "users"}, {Schema: "db_b", Relation: "users"}} {
		if !tables[want] {
			t.Fatalf("missing table %#v in %#v", want, tables)
		}
	}
	if len(tables) != 2 {
		t.Fatalf("tables merged across databases: %#v", tables)
	}

	if len(got.Issues) != 2 {
		t.Fatalf("Issues=%d, want 2 (db_a.users and db_b.users must not merge)", len(got.Issues))
	}
	issuesBySchema := map[string]*analysis.Issue{}
	for _, issue := range got.Issues {
		issuesBySchema[issue.Schema] = issue
	}
	for _, schema := range []string{"db_a", "db_b"} {
		issue := issuesBySchema[schema]
		if issue == nil || issue.Table != "users" || len(issue.Suggestions) != 1 {
			t.Fatalf("%s issue identity or suggestion missing: %#v", schema, issue)
		}
		if target := issue.Suggestions[0].Target; target == nil || *target != (analysis.RelationRef{Schema: schema, Relation: "users"}) {
			t.Fatalf("%s suggestion target = %#v", schema, target)
		}
	}

	native := got.Assessment.NativePlan
	if native == nil || len(native.Summary.Relations) != 2 {
		t.Fatalf("NativePlan=%#v, want both mapped users", native)
	}

	if len(got.Assessment.Evaluations) != 1 {
		t.Fatalf("Evaluations=%#v", got.Assessment.Evaluations)
	}
	evaluation := got.Assessment.Evaluations[0]
	if evaluation.Baseline == nil || evaluation.Candidate == nil || evaluation.Comparison == nil || evaluation.Comparison.Cost == nil {
		t.Fatalf("evaluation is incomplete: %#v", evaluation)
	}
	if ratio := evaluation.Comparison.Cost.ModelCostRatio; ratio == nil || *ratio != 0.4 {
		t.Fatalf("model cost ratio = %#v", ratio)
	}
	if evaluation.Baseline.Context.ModelIdentity.Unit != "INTERNAL_COST_UNIT" {
		t.Fatalf("model identity = %#v", evaluation.Baseline.Context.ModelIdentity)
	}

	payload, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), `"tables_analyzed":["users"]`) {
		t.Fatalf("public report collapsed tables to bare names: %s", payload)
	}
}

func TestToAnalysisResultUnmappedAndAmbiguousAccessDoNotFabricateRelations(t *testing.T) {
	got := buildTestPublicReport(&optimizer.OptimizeResult{
		NativeExplain: &optimizer.NativeExplainBaseline{
			Engine: "MYSQL", QueryCost: float64Pointer(9),
			Accesses: []optimizer.NativeAccessSnapshot{
				{Table: "users", Database: "db_a", PhysicalTable: "users", Alias: "u", BindingStatus: "MAPPED", AccessMethod: "ref", RowsExamined: 1, OutputRows: 1},
				{Table: "orphan", BindingStatus: "UNMAPPED", AccessMethod: "ALL", RowsExamined: 100},
				{Table: "users", Database: "db_b", PhysicalTable: "users", BindingStatus: "AMBIGUOUS", AccessMethod: "ALL", RowsExamined: 99},
			},
		},
	})
	native := got.Assessment.NativePlan
	if native == nil {
		t.Fatal("NativePlan missing")
	}
	if len(native.Summary.Relations) != 1 {
		t.Fatalf("Relations=%#v, want only the MAPPED access", native.Summary.Relations)
	}
	relation := native.Summary.Relations[0]
	if relation.Schema != "db_a" || relation.Relation != "users" || relation.Alias != "u" {
		t.Fatalf("mapped relation = %#v", relation)
	}
	if len(native.Summary.Limitations) < 2 {
		t.Fatalf("UNMAPPED/AMBIGUOUS must become Limitations, got %#v", native.Summary.Limitations)
	}
	features := map[string]bool{}
	for _, limitation := range native.Summary.Limitations {
		if limitation.Code != analysis.DiagnosticNotEvaluablePlan || limitation.Stage != analysis.StageExplain {
			t.Fatalf("limitation = %#v, want NOT_EVALUABLE_PLAN/EXPLAIN", limitation)
		}
		features[limitation.Feature] = true
	}
	if !features["orphan"] || !features["users"] {
		t.Fatalf("UNMAPPED/AMBIGUOUS features missing: %#v", native.Summary.Limitations)
	}
}

func TestToAnalysisResultNotEvaluableClearsBaselineAndKeepsPrivateReason(t *testing.T) {
	got := buildTestPublicReport(&optimizer.OptimizeResult{
		WhatIf: &optimizer.WhatIfEvaluation{
			Status: optimizer.StatusNotEvaluableStats, Scope: optimizer.ScopeWholeQuery, Confidence: 0.2,
			Model:     optimizer.CostModelIdentity{Name: "SQL_GUNYU_INTERNAL", Version: "mysql-internal-1", Unit: "INTERNAL_COST_UNIT"},
			Baseline:  optimizer.ModelPlanEstimate{TotalCost: 99, OutputRows: 10},
			Candidate: optimizer.ModelPlanEstimate{TotalCost: 12, OutputRows: 10},
			Change:    optimizer.PredictedChange{CostRatio: 0.1, CostReductionPercent: 90},
		},
	})
	if len(got.Assessment.Evaluations) != 1 {
		t.Fatalf("Evaluations=%#v", got.Assessment.Evaluations)
	}
	evaluation := got.Assessment.Evaluations[0]
	if evaluation.Status != "NOT_EVALUABLE" {
		t.Fatalf("Status=%s, want the public NOT_EVALUABLE status", evaluation.Status)
	}
	if evaluation.Baseline != nil || evaluation.Comparison != nil {
		t.Fatalf("NOT_EVALUABLE evaluation must not expose estimates: %#v", evaluation)
	}
	if evaluation.Decision.ReasonCode != string(optimizer.StatusNotEvaluableStats) {
		t.Fatalf("private reason missing: %#v", evaluation.Decision)
	}
}

func TestToAnalysisResultMetadataUnavailableMapsPublicStageAndCode(t *testing.T) {
	got := buildTestPublicReport(&optimizer.OptimizeResult{
		Status: optimizer.AnalysisStatusPartial,
		Warnings: []optimizer.Diagnostic{{
			Code: "METADATA_UNAVAILABLE", Message: "full relation statistics or samples are unavailable",
			Database: "db_a", Table: "users",
		}},
	})
	if got.Summary.Status != analysis.AnalysisStatusPartial {
		t.Fatalf("Status=%s, want PARTIAL", got.Summary.Status)
	}
	if len(got.Assessment.Limitations) != 1 {
		t.Fatalf("Limitations=%#v", got.Assessment.Limitations)
	}
	limitation := got.Assessment.Limitations[0]
	if limitation.Code != string(analysis.DiagnosticMetadataUnavailable) {
		t.Fatalf("Code=%s, want METADATA_UNAVAILABLE", limitation.Code)
	}
	if len(limitation.Targets) != 0 || limitation.Message.Text == "" {
		t.Fatalf("limitation = %#v", limitation)
	}
}

func float64Pointer(v float64) *float64 {
	return &v
}
