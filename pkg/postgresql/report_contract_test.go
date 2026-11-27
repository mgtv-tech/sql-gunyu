package postgresql

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestPublicPredicateLocations(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, tc := range []struct {
		name, sql string
		count     int
	}{
		{"repeated", "SELECT id FROM orders WHERE note = NULL OR note = NULL", 2},
		{"reversed", "SELECT id FROM orders WHERE NULL = note OR NULL = note", 2},
		{"union", "SELECT id FROM orders WHERE note = NULL UNION ALL SELECT id FROM orders WHERE note = NULL", 2},
		{"multiline", "SELECT id\nFROM orders\nWHERE note = NULL OR note = NULL", 2},
		{"spaces", "SELECT  id FROM orders WHERE   note = NULL OR note = NULL", 2},
		{"valid_null_tests", "SELECT id FROM orders WHERE note IS NULL OR note IS NOT NULL", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var expected []string
			for _, language := range []string{"en", "zh-CN"} {
				report, err := agent.AnalyzeStatic(context.Background(), tc.sql, analysis.WithLanguage(language))
				if err != nil {
					t.Fatal(err)
				}
				if err := report.ValidateReferences(); err != nil {
					t.Fatal(err)
				}
				var ids []string
				locations := map[int]bool{}
				for _, issue := range report.Issues {
					if issue.Code != "NULL_COMPARISON" {
						continue
					}
					if len(issue.Targets) != 1 || issue.Targets[0].Location == nil {
						t.Fatalf("missing occurrence location: %+v", issue)
					}
					location := issue.Targets[0].Location
					if locations[location.StartOffset] || location.EndOffset <= location.StartOffset || location.Line < 1 || location.Column < 1 {
						t.Fatalf("invalid/distinct occurrence location: %+v", location)
					}
					locations[location.StartOffset] = true
					ids = append(ids, issue.ID)
				}
				sort.Strings(ids)
				if len(ids) != tc.count {
					t.Fatalf("NULL diagnostics=%v want=%d", ids, tc.count)
				}
				if language == "en" {
					expected = ids
				} else if !reflect.DeepEqual(ids, expected) {
					t.Fatal("language changed occurrence identity")
				}
				wire, err := json.Marshal(report)
				if err != nil {
					t.Fatal(err)
				}
				for _, private := range []string{"query_block_path", "occurrence_path"} {
					if strings.Contains(string(wire), private) {
						t.Fatalf("private %s leaked", private)
					}
				}
			}
		})
	}
}

func TestQuotedRelationsAndCTETargetIdentity(t *testing.T) {
	for _, sql := range []string{
		`SELECT a.id,b.id FROM "Shop"."Foo" a JOIN "Shop".foo b ON a.id=b.id`,
		`WITH foo AS (SELECT id FROM "Shop"."Bar") UPDATE "Shop"."Foo" SET name='x' WHERE id IN (SELECT id FROM foo)`,
	} {
		statement, err := pgparser.Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		requests := relationRequests(statement)
		if len(requests) != 2 {
			t.Fatalf("physical requests=%+v", requests)
		}
		identities := map[string]bool{}
		for _, request := range requests {
			identities[request.Schema+"."+request.Name] = true
		}
		if !identities["Shop.Foo"] {
			t.Fatalf("quoted target case lost: %+v", requests)
		}
		if strings.HasPrefix(sql, "WITH") {
			if !identities["Shop.Bar"] || identities[".foo"] {
				t.Fatal("CTE reference borrowed physical write-target identity")
			}
		} else if !identities["Shop.foo"] {
			t.Fatal("quoted and folded names collapsed")
		}
	}
	facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, Status: analysis.AnalysisStatusComplete}
	for _, name := range []string{"Foo", "foo"} {
		facts.TablesAnalyzed = append(facts.TablesAnalyzed, analysis.RelationRef{Schema: "Shop", Relation: name})
		facts.Issues = append(facts.Issues, &analysis.Issue{Rule: "PG.SELECT_STAR", Type: "SELECT_STAR", Source: analysis.IssueSourceAST, Schema: "Shop", Table: name})
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if len(report.Issues) != 2 || len(report.Tables) != 2 || report.Issues[0].ID == report.Issues[1].ID || report.Tables[0].ID == report.Tables[1].ID {
		t.Fatalf("case identity collapsed: %+v", report)
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}

func migrationOrderedCandidateFacts() *analysis.Result {
	table := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, "fixture", "items")
	issue := &analysis.Issue{Rule: "PG.SEQUENTIAL_SCAN", Type: "SEQUENTIAL_SCAN", Source: analysis.IssueSourceCombined, Schema: "fixture", Table: "items", Column: "tenant_id", Clause: "WHERE"}
	facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Status: analysis.AnalysisStatusComplete, Issues: []*analysis.Issue{issue}, Recording: &analysis.Recording{Tables: []analysis.TableSnapshot{table}}}
	for i, columns := range [][]string{{"tenant_id", "created_at"}, {"created_at", "tenant_id"}} {
		id := []string{"candidate-forward", "candidate-reversed"}[i]
		issue.Suggestions = append(issue.Suggestions, &analysis.Suggestion{ID: id, Type: analysis.SuggestionIndex, Summary: "Review ordered index", Action: &analysis.Action{Type: analysis.ActionSQL, SQL: "untrusted legacy SQL"}})
		design := analysis.IndexDefinition{Name: "idx_same_name", Method: "btree", PredicateStatus: "NONE"}
		for _, column := range columns {
			design.Keys = append(design.Keys, analysis.IndexKeyPart{Column: column, Direction: "ASC", NullOrdering: "NULLS LAST"})
		}
		facts.Recording.IndexCandidates = append(facts.Recording.IndexCandidates, analysis.RecordedIndexCandidate{SuggestionID: id, Safe: true, Target: analysis.SQLTarget{TableID: table.ID, Columns: columns, BindingStatus: "BOUND"}, Design: design})
	}
	return facts
}

func TestPublicOrderedCandidatesKeepOneIssue(t *testing.T) {
	var expected []byte
	var issueID string
	for _, reverse := range []bool{false, true} {
		facts := migrationOrderedCandidateFacts()
		if reverse {
			facts.Issues[0].Suggestions[0], facts.Issues[0].Suggestions[1] = facts.Issues[0].Suggestions[1], facts.Issues[0].Suggestions[0]
		}
		before, _ := json.Marshal(facts)
		report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
		if err := report.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(report.Issues) != 1 || len(report.Assessment.Candidates) != 2 || report.Assessment.Candidates[0].ID == report.Assessment.Candidates[1].ID {
			t.Fatalf("design order changed diagnosis/candidate cardinality: %+v", report.Assessment.Candidates)
		}
		for _, candidate := range report.Assessment.Candidates {
			if !reflect.DeepEqual(candidate.IssueIDs, []string{report.Issues[0].ID}) || len(candidate.Actions) != 1 || candidate.Actions[0].Index == nil || len(candidate.Actions[0].Index.Keys) != 2 {
				t.Fatalf("invalid candidate identity/keys: %+v", candidate)
			}
		}
		for _, rec := range report.Recommendations {
			for _, action := range rec.Actions {
				if action.Execution.SQL != "" {
					t.Fatal("unqualified legacy SQL released")
				}
			}
		}
		if issueID != "" && issueID != report.Issues[0].ID {
			t.Fatal("candidate traversal changed issue identity")
		}
		issueID = report.Issues[0].ID
		after, _ := json.Marshal(facts)
		if string(before) != string(after) {
			t.Fatal("projection mutated facts")
		}
		wire, _ := json.Marshal(report)
		if expected != nil && string(wire) != string(expected) {
			t.Fatal("candidate input order changed report")
		}
		expected = wire
		facts.Issues[0].Suggestions = nil
		facts.Recording.IndexCandidates = nil
		facts.Issues[0].ID = "different-private-id"
		facts.Issues[0].Description = analysis.PlainMessage("different localized description")
		without := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
		if len(without.Issues) != 1 || without.Issues[0].ID != issueID {
			t.Fatal("removing physical alternatives changed diagnosis identity")
		}
	}
}

func TestPublicCostEvidenceSafety(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		baseline, candidate, beforeRows, afterRows float64
		valid                                      bool
	}{
		{"comparable", 100, 50, 20, 20, true}, {"different_estimated_rows", 100, 50, 20, 10, true},
		{"nan", 100, math.NaN(), 20, 20, false}, {"infinity", 100, math.Inf(1), 20, 20, false}, {"negative", 100, -1, 20, 20, false},
		{"zero_baseline", 0, 0, 20, 20, true}, {"invalid_baseline", math.NaN(), 50, 20, 20, false},
		{"invalid_rows", 100, 50, 20, math.NaN(), false}, {"negative_rows", 100, 50, -1, -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := migrationOrderedCandidateFacts()
			facts.Issues[0].Suggestions = facts.Issues[0].Suggestions[:1]
			facts.Recording.IndexCandidates = facts.Recording.IndexCandidates[:1]
			facts.WhatIf = &analysis.WhatIfEvaluation{Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery, Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
				ModelIdentity: analysis.CostModelIdentity{Engine: analysis.EnginePostgreSQL, Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Profile: "postgresql/17/v1", Unit: "POSTGRESQL_NATIVE_COST"},
				Baseline:      &analysis.CostEstimate{Cost: tc.baseline, OutputRows: tc.beforeRows}, Candidates: []analysis.CandidateCost{{ID: "idx_same_name", Status: analysis.WhatIfComplete, SuggestionIDs: []string{"candidate-forward"}, Estimate: &analysis.CostEstimate{Cost: tc.candidate, OutputRows: tc.afterRows}}}, SelectedSuggestions: []string{"candidate-forward"}}
			report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
			if len(report.Assessment.Evaluations) != 1 {
				t.Fatalf("evaluations=%+v", report.Assessment.Evaluations)
			}
			evaluation := report.Assessment.Evaluations[0]
			if tc.valid {
				if evaluation.Comparison == nil {
					t.Fatal("valid same-model comparison lost")
				}
				if tc.baseline == 0 && evaluation.Comparison.Cost != nil {
					t.Fatal("zero baseline fabricated a relative benefit")
				}
				if evaluation.Baseline.Plan.ID == evaluation.Candidate.Plan.ID || evaluation.Decision.Subject.ObjectID != evaluation.ID {
					t.Fatal("baseline/candidate plan identities or evaluation decision ownership collapsed")
				}
			} else if evaluation.Status != "NOT_EVALUABLE" || evaluation.Comparison != nil || len(report.Recommendations) != 0 {
				t.Fatalf("invalid cost/cardinality: status=%s comparison=%v recommendations=%d", evaluation.Status, evaluation.Comparison != nil, len(report.Recommendations))
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if _, err := json.Marshal(report); err != nil {
				t.Fatalf("invalid numeric value escaped wire: %v", err)
			}
		})
	}
}

func TestPublicMessageReferenceMatrix(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, tc := range []struct{ sql, rule string }{
		{"SELECT id FROM users LIMIT 10", "PG.LIMIT_WITHOUT_ORDER"},
		{"SELECT * FROM users", "PG.SELECT_STAR"},
		{"UPDATE users SET age=20", "PG.DML_WITHOUT_WHERE"},
		{"SELECT id FROM users LIMIT 10 OFFSET 999999", "PG.LARGE_OFFSET"},
		{"WITH c AS (SELECT * FROM users) SELECT id FROM c", "PG.SELECT_STAR"},
	} {
		t.Run(tc.rule+tc.sql, func(t *testing.T) {
			r, err := agent.AnalyzeStatic(context.Background(), tc.sql, analysis.WithLanguage("en"))
			if err != nil {
				t.Fatal(err)
			}
			var original *analysis.Issue
			for _, issue := range r.Issues {
				if issue.Rule == tc.rule {
					original = issue
				}
			}
			if original == nil {
				t.Fatalf("missing %s: %+v", tc.rule, r.Issues)
			}
			if original.Description.Ref.ID == "" || original.Description.Ref.Default == "" {
				t.Fatal("persisted message reference missing")
			}
			wire, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			var stored analysis.AnalyzeResult
			if err := json.Unmarshal(wire, &stored); err != nil {
				t.Fatal(err)
			}
			chinese := agent.RenderResult(&stored, "zh-CN")
			var translated *analysis.Issue
			for _, issue := range chinese.Issues {
				if issue.ID == original.ID {
					translated = issue
				}
			}
			if translated == nil || translated.Description.Text == original.Description.Text || translated.Description.Text == "" || translated.Type != original.Type || translated.Table != original.Table || translated.Column != original.Column || !reflect.DeepEqual(translated.Targets, original.Targets) {
				t.Fatal("relocalization lost semantic identity or translation")
			}
		})
	}
}

func TestPublicSemanticIssueOrderAndCostSeparation(t *testing.T) {
	var expected []byte
	for _, reverse := range []bool{false, true} {
		facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, Status: analysis.AnalysisStatusComplete,
			Issues: []*analysis.Issue{{Rule: "PG.SELECT_STAR", Type: "SELECT_STAR", Source: analysis.IssueSourceAST, Severity: analysis.SeverityNotice, Table: "users"}, {Rule: "PG.LIMIT_WITHOUT_ORDER", Type: "LIMIT_WITHOUT_ORDER_BY", Source: analysis.IssueSourceAST, Severity: analysis.SeverityNotice, Table: "users"}, {Rule: "PG.DML_WITHOUT_WHERE", Type: "UPDATE_WITHOUT_WHERE", Source: analysis.IssueSourceAST, Severity: analysis.SeverityWarning, Table: "users"}}}
		if reverse {
			facts.Issues[0], facts.Issues[2] = facts.Issues[2], facts.Issues[0]
		}
		r := (&AnalysisAgent{}).buildReport(facts, "STATIC", analysis.RequestOptions{})
		wire, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if expected != nil && string(expected) != string(wire) {
			t.Fatal("semantic issue sorting depends on discovery order")
		}
		expected = wire
	}
	if _, exists := reflect.TypeOf(analysis.Suggestion{}).FieldByName("Cost"); exists {
		t.Fatal("legacy per-suggestion cost escaped")
	}
	wire, err := json.Marshal(&analysis.Suggestion{ID: "index", Type: analysis.SuggestionIndex, Summary: "Review index"})
	if err != nil || strings.Contains(string(wire), `"cost"`) {
		t.Fatal("legacy cost serialized")
	}
}

func TestPublicSuggestionOrderAndIsolation(t *testing.T) {
	facts := migrationOrderedCandidateFacts()
	facts.Recording.IndexCandidates = nil
	facts.Issues[0].Suggestions = []*analysis.Suggestion{
		{ID: "first", Priority: 10, Summary: "beta"},
		{ID: "last", Priority: 10, Summary: "alpha"},
		{ID: "urgent", Priority: 20, Summary: "urgent", Target: &analysis.RelationRef{Schema: "fixture", Relation: "items"},
			SummaryRef: &analysis.MessageRef{ID: "summary", Default: "urgent", Args: map[string]any{"nested": []string{"original"}}},
			ReasonRef:  &analysis.MessageRef{ID: "reason", Default: "reason", Args: map[string]any{"table": "items"}}},
	}
	before, _ := json.Marshal(facts)
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	var summaries []string
	for _, suggestion := range report.Issues[0].Suggestions {
		summaries = append(summaries, suggestion.Summary)
	}
	if !reflect.DeepEqual(summaries, []string{"urgent", "alpha", "beta"}) {
		t.Fatalf("priority/semantic ordering=%v", summaries)
	}
	suggestion := report.Issues[0].Suggestions[0]
	suggestion.Target.Relation = "changed"
	suggestion.SummaryRef.Args["nested"].([]string)[0] = "changed"
	suggestion.ReasonRef.Args["table"] = "changed"
	after, _ := json.Marshal(facts)
	if string(before) != string(after) {
		t.Fatal("public suggestion mutation reached engine facts")
	}
}

func TestPublicUnavailableEvidence(t *testing.T) {
	for _, candidate := range []bool{false, true} {
		t.Run(map[bool]string{false: "whole_query", true: "candidate"}[candidate], func(t *testing.T) {
			facts := migrationOrderedCandidateFacts()
			facts.Status = analysis.AnalysisStatusPartial
			facts.WhatIf = &analysis.WhatIfEvaluation{Status: analysis.WhatIfNotEvaluable, Scope: analysis.CostScopeWholeQuery,
				Baseline: &analysis.CostEstimate{Cost: 99, OutputRows: 10},
				Warnings: []analysis.Diagnostic{{Code: analysis.DiagnosticStatisticsMissing, Stage: analysis.StageMetadata, Message: "private estimator context"}}}
			if candidate {
				facts.WhatIf.Candidates = []analysis.CandidateCost{{ID: "candidate", SuggestionIDs: []string{"candidate-forward", "candidate-reversed"}, Status: analysis.WhatIfNotEvaluable, Estimate: &analysis.CostEstimate{Cost: 12, OutputRows: 10}, Reason: "private estimator context"}}
			}
			report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
			if len(report.Assessment.Evaluations) != 1 || len(report.Issues) != 1 || len(report.Recommendations) != 0 || report.Summary.Status != analysis.AnalysisStatusPartial {
				t.Fatalf("unavailable report lost diagnosis/boundary: %+v", report.Summary)
			}
			evaluation := report.Assessment.Evaluations[0]
			if evaluation.Status != "NOT_EVALUABLE" || evaluation.Baseline != nil || evaluation.Candidate != nil || evaluation.Comparison != nil || evaluation.Decision.ReasonCode == "" {
				t.Fatalf("unavailable estimates leaked: %+v", evaluation)
			}
			if len(report.Assessment.Limitations) != 1 || report.Assessment.Limitations[0].Code != string(analysis.DiagnosticStatisticsMissing) {
				t.Fatal("structured statistics failure reason lost")
			}
			wire, err := json.Marshal(report)
			if err != nil || strings.Contains(string(wire), "private estimator context") {
				t.Fatalf("private reason escaped: %v", err)
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPublicIncompleteCostEvidence(t *testing.T) {
	for _, kind := range []string{"missing_baseline", "missing_candidate", "missing_both", "parent_not_evaluable"} {
		t.Run(kind, func(t *testing.T) {
			facts := migrationOrderedCandidateFacts()
			facts.Issues[0].Suggestions = facts.Issues[0].Suggestions[:1]
			facts.Recording.IndexCandidates = facts.Recording.IndexCandidates[:1]
			facts.WhatIf = &analysis.WhatIfEvaluation{Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery, Baseline: &analysis.CostEstimate{Cost: 100, OutputRows: 20}, Candidates: []analysis.CandidateCost{{ID: "candidate", Status: analysis.WhatIfComplete, Estimate: &analysis.CostEstimate{Cost: 50, OutputRows: 20}, SuggestionIDs: []string{"candidate-forward"}}}, SelectedSuggestions: []string{"candidate-forward"}}
			switch kind {
			case "missing_baseline":
				facts.WhatIf.Baseline = nil
			case "missing_candidate":
				facts.WhatIf.Candidates[0].Estimate = nil
			case "missing_both":
				facts.WhatIf.Baseline = nil
				facts.WhatIf.Candidates[0].Estimate = nil
			case "parent_not_evaluable":
				facts.WhatIf.Status = analysis.WhatIfNotEvaluable
			}
			report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
			if len(report.Assessment.Evaluations) != 1 {
				t.Fatal("evaluation missing")
			}
			evaluation := report.Assessment.Evaluations[0]
			if evaluation.Status != "NOT_EVALUABLE" || evaluation.Baseline != nil || evaluation.Candidate != nil || evaluation.Comparison != nil || report.Summary.Status != analysis.AnalysisStatusPartial || len(report.Recommendations) != 0 {
				t.Fatalf("incomplete evidence retained evaluated status: status=%s baseline=%v candidate=%v comparison=%v recommendations=%d", evaluation.Status, evaluation.Baseline != nil, evaluation.Candidate != nil, evaluation.Comparison != nil, len(report.Recommendations))
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPublicMetadataFailureProjection(t *testing.T) {
	facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, Status: analysis.AnalysisStatusPartial,
		Warnings: []analysis.Diagnostic{{Code: analysis.DiagnosticMetadataUnavailable, Stage: analysis.StageMetadata, Feature: "relation_catalog", Message: "postgres://private-role:private-secret@private-host/db"}}}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if report.Summary.Status != analysis.AnalysisStatusPartial || len(report.Assessment.Limitations) != 1 {
		t.Fatalf("metadata failure projection=%+v", report.Summary)
	}
	limitation := report.Assessment.Limitations[0]
	if limitation.Code != string(analysis.DiagnosticMetadataUnavailable) || len(limitation.Targets) != 0 || limitation.Message.Text == "" || limitation.Message.Ref.Args["stage"] != string(analysis.StageMetadata) || limitation.Message.Ref.Args["feature"] != "relation_catalog" {
		t.Fatalf("metadata code/stage lost: %+v", limitation)
	}
	wire, err := json.Marshal(report)
	if err != nil || strings.Contains(string(wire), "private-") {
		t.Fatalf("private connection error escaped: %v", err)
	}
}

func TestPublicRelationWireIdentity(t *testing.T) {
	facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, Database: "request_default", Status: analysis.AnalysisStatusComplete}
	for _, schema := range []string{"db_a", "db_b"} {
		facts.TablesAnalyzed = append(facts.TablesAnalyzed, analysis.RelationRef{Schema: schema, Relation: "users"})
		facts.Issues = append(facts.Issues, &analysis.Issue{Rule: "PG.SELECT_STAR", Type: "SELECT_STAR", Source: analysis.IssueSourceAST, Schema: schema, Table: "users", Suggestions: []*analysis.Suggestion{{ID: "suggestion-" + schema, Type: analysis.SuggestionIndex, Summary: "Review index", Target: &analysis.RelationRef{Schema: schema, Relation: "users"}}}})
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if len(report.Issues) != 2 || len(report.Tables) != 2 || report.Issues[0].ID == report.Issues[1].ID || report.Tables[0].ID == report.Tables[1].ID {
		t.Fatal("same name in different schemas collapsed")
	}
	for _, issue := range report.Issues {
		if issue.Schema == "request_default" || issue.Schema == "" || len(issue.Suggestions) != 1 || issue.Suggestions[0].Target.Schema != issue.Schema {
			t.Fatal("request default replaced relation ownership")
		}
		wire, err := json.Marshal(issue)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(wire), `"schema":"`+issue.Schema+`"`) {
			t.Fatal("issue schema absent from wire")
		}
	}
	for _, schema := range []string{"", "db_a"} {
		relation := analysis.RelationRef{Schema: schema, Relation: "users"}
		wire, err := json.Marshal(relation)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(wire), `"schema"`) != (schema != "") || !strings.Contains(string(wire), `"relation":"users"`) {
			t.Fatalf("relation wire=%s", wire)
		}
		issue := &analysis.Issue{Rule: "PG.SELECT_STAR", Type: "SELECT_STAR", Table: "users", Schema: schema}
		wire, err = json.Marshal(issue)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(wire), `"schema"`) != (schema != "") {
			t.Fatalf("issue wire=%s", wire)
		}
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkPublicReport(b *testing.B) {
	facts := migrationOrderedCandidateFacts()
	facts.WhatIf = &analysis.WhatIfEvaluation{Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery, Provider: analysis.CostProviderPostgreSQLNativeHypoPG, ModelIdentity: analysis.CostModelIdentity{Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST"}, Baseline: &analysis.CostEstimate{Cost: 100, OutputRows: 20}, Candidates: []analysis.CandidateCost{{ID: "candidate", Status: analysis.WhatIfComplete, Estimate: &analysis.CostEstimate{Cost: 50, OutputRows: 20}, SuggestionIDs: []string{"candidate-forward"}}}}
	agent := &AnalysisAgent{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		report := agent.buildReport(facts, "CONNECTED", analysis.RequestOptions{})
		if len(report.Assessment.Evaluations) != 1 || len(report.Assessment.Candidates) != 2 {
			b.Fatal("report lost facts")
		}
	}
}

func TestCrossSchemaReportKeepsComparableCosts(t *testing.T) {
	const sql = "SELECT a.id FROM db_a.users a JOIN db_b.users b ON a.id=b.id"
	ratio, reduction, nativeCost := 0.4, 60.0, 12.0
	facts := &analysis.Result{
		SQL: sql, Engine: analysis.EnginePostgreSQL, Database: "request_database", Status: analysis.AnalysisStatusComplete,
		NativeExplain: &analysis.NativeExplainSummary{Engine: analysis.EnginePostgreSQL, RootNodeType: "Hash Join", TotalCost: &nativeCost},
		WhatIf: &analysis.WhatIfEvaluation{
			Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery, Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
			ModelIdentity: analysis.CostModelIdentity{Engine: analysis.EnginePostgreSQL, Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST"},
			Baseline:      &analysis.CostEstimate{Cost: 100, OutputRows: 10},
			Candidates:    []analysis.CandidateCost{{ID: "joint-design", Status: analysis.WhatIfComplete, Estimate: &analysis.CostEstimate{Cost: 40, OutputRows: 10}, ModelCostRatio: &ratio, ModelCostReductionPercent: &reduction, Interpretation: analysis.CostInterpretationRelativeNativePlannerCostOnly}},
		},
	}
	for i, schema := range []string{"db_a", "db_b"} {
		facts.TablesAnalyzed = append(facts.TablesAnalyzed, analysis.RelationRef{Schema: schema, Relation: "users"})
		facts.Issues = append(facts.Issues, &analysis.Issue{
			Rule: "PG.SELECT_STAR", Source: analysis.IssueSourceAST, Type: "SELECT_STAR", Severity: analysis.SeverityWarning, Schema: schema, Table: "users",
			Suggestions: []*analysis.Suggestion{{ID: "index-" + schema, Type: analysis.SuggestionIndex, Summary: "Review users index", Target: &analysis.RelationRef{Schema: schema, Relation: "users"}}},
		})
		facts.NativeExplain.Relations = append(facts.NativeExplain.Relations, analysis.NativeRelationAccess{Schema: schema, Relation: "users", Alias: []string{"a", "b"}[i], NativeMethod: "Seq Scan", EstimatedRows: 10})
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if report.Context.Engine != analysis.EnginePostgreSQL || report.Context.Database != "request_database" || len(report.Tables) != 2 || len(report.Issues) != 2 {
		t.Fatalf("cross-schema report identity lost: %+v", report)
	}
	tables := map[string]bool{}
	for _, table := range report.Tables {
		if table.Identity.Name != "users" {
			t.Fatalf("table identity=%+v", table.Identity)
		}
		tables[table.Identity.Schema] = true
	}
	if !tables["db_a"] || !tables["db_b"] {
		t.Fatalf("same-name tables collapsed: %v", tables)
	}
	for _, issue := range report.Issues {
		if !tables[issue.Schema] || issue.Table != "users" || len(issue.Suggestions) != 1 {
			t.Fatalf("issue lost owning schema: %+v", issue)
		}
		if target := issue.Suggestions[0].Target; target == nil || *target != (analysis.RelationRef{Schema: issue.Schema, Relation: "users"}) {
			t.Fatalf("suggestion crossed schemas: %+v", target)
		}
	}
	if report.Assessment.NativePlan == nil || len(report.Assessment.NativePlan.Summary.Relations) != 2 || len(report.Assessment.Evaluations) != 1 {
		t.Fatalf("native/model summary lost: %+v", report.Assessment)
	}
	nativeSchemas := map[string]bool{}
	for _, relation := range report.Assessment.NativePlan.Summary.Relations {
		nativeSchemas[relation.Schema] = relation.Relation == "users"
	}
	if !nativeSchemas["db_a"] || !nativeSchemas["db_b"] {
		t.Fatalf("native summary merged relations: %v", nativeSchemas)
	}
	evaluation := report.Assessment.Evaluations[0]
	if evaluation.Baseline == nil || evaluation.Candidate == nil || evaluation.Comparison == nil || evaluation.Comparison.Cost == nil {
		t.Fatalf("complete model comparison lost: %+v", evaluation)
	}
	if got := evaluation.Comparison.Cost.ModelCostRatio; got == nil || *got != ratio || evaluation.Baseline.Context.ModelIdentity.Unit != "POSTGRESQL_NATIVE_COST" || evaluation.Candidate.Context.ModelIdentity != evaluation.Baseline.Context.ModelIdentity {
		t.Fatalf("model comparison identity/ratio changed: %+v", evaluation)
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(report); err != nil {
		t.Fatal(err)
	}
}

func TestStaticReportHasNoStorageTruncation(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	sql := "SELECT id FROM orders WHERE note = NULL /*" + strings.Repeat("x", (4<<20)+1) + "*/"
	report, err := agent.AnalyzeStatic(context.Background(), sql, func(options *analysis.RequestOptions) {
		options.RuleNames = []string{"PG.NULL_COMPARISON"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Context.SQL != sql || len(report.Issues) != 1 || report.Issues[0].Code != "NULL_COMPARISON" {
		t.Fatal("large SQL lost its source or diagnostic")
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(report)
	if err != nil || len(encoded) <= 4<<20 {
		t.Fatalf("report truncated: bytes=%d error=%v", len(encoded), err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"findings", "artifacts"} {
		if _, exists := wire[field]; exists {
			t.Fatalf("storage-only field %s entered library report", field)
		}
	}
}
