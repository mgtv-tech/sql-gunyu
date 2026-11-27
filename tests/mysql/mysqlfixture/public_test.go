package mysqlfixture

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestRecommendedModelComparisonRejectsInvalidEvidence(t *testing.T) {
	makeReport := func() *analysis.AnalyzeResult {
		rows := 100.0
		ctx := analysis.EvaluationContext{Provider: "INTERNAL", Scope: "WHOLE_QUERY", ModelIdentity: analysis.CostModelIdentity{Unit: "MODEL_COST", Revision: "fixture"}, LogicalQueryFingerprint: "query", StatisticsIdentity: "statistics"}
		r := analysis.NewReport(analysis.NewReportContext(analysis.AnalysisContext{}, "CONNECTED"), analysis.AnalysisStatusPartial)
		r.Recommendations = []analysis.Recommendation{{Kind: "INDEX", Validation: analysis.RecommendationValidation{ModelComparison: analysis.ValidationRecord{EvaluationID: "evaluation"}}, Actions: []analysis.RecommendedAction{{Definition: analysis.ActionPayload{Index: &analysis.IndexDefinition{Name: "idx_city", Keys: []analysis.IndexKeyPart{{Column: "city"}}}}}}}}
		r.Assessment.Evaluations = []analysis.EvaluationReport{{ID: "evaluation", Baseline: &analysis.EvaluationAlternative{Context: ctx, Plan: &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 100, OutputRows: &rows}}}, Candidate: &analysis.EvaluationAlternative{Context: ctx, UsedIndexes: []string{"idx_city"}, Plan: &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 10, OutputRows: &rows}}}}}
		return r
	}
	r := makeReport()
	_, views, err := PublicProposals(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"model_cost_decreased", "same_output_rows", "same_cost_space", "candidate_index_used"} {
		if views[0][key] != true {
			t.Fatalf("valid comparison rejected: %s=%v", key, views[0][key])
		}
	}
	for _, tc := range []struct {
		name, field string
		mutate      func(*analysis.EvaluationReport)
	}{
		{"wrong index", "candidate_index_used", func(e *analysis.EvaluationReport) { e.Candidate.UsedIndexes = []string{"other"} }},
		{"higher cost", "model_cost_decreased", func(e *analysis.EvaluationReport) { e.Candidate.Plan.Summary.TotalCost = 200 }},
		{"invalid cost", "model_cost_decreased", func(e *analysis.EvaluationReport) { e.Baseline.Plan.Summary.TotalCost = math.NaN() }},
		{"negative cost", "model_cost_decreased", func(e *analysis.EvaluationReport) { e.Candidate.Plan.Summary.TotalCost = -1 }},
		{"missing rows", "same_output_rows", func(e *analysis.EvaluationReport) { e.Candidate.Plan.Summary.OutputRows = nil }},
		{"different rows", "same_output_rows", func(e *analysis.EvaluationReport) { n := 1.0; e.Candidate.Plan.Summary.OutputRows = &n }},
		{"different statistics", "same_cost_space", func(e *analysis.EvaluationReport) { e.Candidate.Context.StatisticsIdentity = "other" }},
		{"different unit", "same_cost_space", func(e *analysis.EvaluationReport) { e.Candidate.Context.ModelIdentity.Unit = "OTHER" }},
		{"missing plan", "model_cost_decreased", func(e *analysis.EvaluationReport) { e.Candidate.Plan = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := makeReport()
			tc.mutate(&r.Assessment.Evaluations[0])
			_, views, err := PublicProposals(r)
			if err != nil {
				t.Fatal(err)
			}
			if views[0][tc.field] == true {
				t.Fatal("invalid comparison accepted")
			}
		})
	}
}

func TestPublicViewsPreserveProposalOwnershipAndColumnOrder(t *testing.T) {
	r := analysis.NewReport(analysis.NewReportContext(analysis.AnalysisContext{SQL: "SELECT * FROM users", Language: "en"}, "CONNECTED"), analysis.AnalysisStatusPartial)
	r.Tables = []analysis.TableSnapshot{analysis.UncollectedTable(analysis.EngineMySQL, "fixture", "users"), analysis.UncollectedTable(analysis.EngineMySQL, "archive", "users")}
	r.Tables[1].References = []analysis.TableReference{{ID: "a", Alias: "u"}, {ID: "b", Alias: "v"}}
	r.Issues = []*analysis.Issue{{ID: "scan", Code: "FULL_TABLE_SCAN"}}
	target := analysis.SQLTarget{TableID: r.Tables[1].ID, BindingStatus: "BOUND"}
	r.Assessment.Candidates = []analysis.CandidateReport{{Kind: "INDEX", Rule: "table_index", Disposition: "NOT_EVALUABLE", IssueIDs: []string{"scan"}, Targets: []analysis.SQLTarget{target}, Actions: []analysis.ActionDefinition{{Kind: "INDEX", Index: &analysis.IndexDefinition{Keys: []analysis.IndexKeyPart{{Column: "city"}, {Column: "id"}}}}}}}
	r.Recommendations = []analysis.Recommendation{{Kind: "INDEX", IssueIDs: []string{"scan"}, Targets: []analysis.SQLTarget{target}, Actions: []analysis.RecommendedAction{{Kind: "INDEX", Execution: analysis.ActionExecution{Availability: "UNAVAILABLE"}}}}}
	candidates, recommendations, err := PublicProposals(r)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(candidates[0]["columns"], [][]string{{"city", "id"}}) || !reflect.DeepEqual(candidates[0]["issue_codes"], []string{"FULL_TABLE_SCAN"}) {
		t.Fatalf("candidate definition changed: %v", candidates)
	}
	wantTargets := []map[string]string{{"database": "archive", "table": "users", "binding_status": "BOUND"}}
	if !reflect.DeepEqual(candidates[0]["targets"], wantTargets) || !reflect.DeepEqual(recommendations[0]["targets"], wantTargets) || !reflect.DeepEqual(recommendations[0]["availability"], []string{"UNAVAILABLE"}) {
		t.Fatalf("proposal ownership or safety changed: %v %v", candidates, recommendations)
	}
	tables := PublicTables(r)
	if !reflect.DeepEqual(tables[1]["aliases"], []string{"u", "v"}) || tables[1]["database"] != "archive" {
		t.Fatalf("physical occurrences collapsed: %v", tables)
	}
	r.Assessment.Candidates[0].IssueIDs = []string{"missing"}
	if _, _, err := PublicProposals(r); err == nil {
		t.Fatal("unresolved issue ownership accepted")
	}
	r.Assessment.Candidates[0].IssueIDs = []string{"scan"}
	r.Assessment.Candidates[0].Targets[0].TableID = "missing"
	if _, _, err := PublicProposals(r); err == nil {
		t.Fatal("unresolved physical target accepted")
	}
}

func TestPublicReferenceChecksRejectDanglingTargets(t *testing.T) {
	r := analysis.NewReport(analysis.NewReportContext(analysis.AnalysisContext{SQL: "SELECT 1", Language: "en"}, "CONNECTED"), analysis.AnalysisStatusPartial)
	if err := CheckPublicReferences(r); err != nil {
		t.Fatal(err)
	}
	r.Tables = []analysis.TableSnapshot{analysis.UncollectedTable(analysis.EngineMySQL, "fixture", "users")}
	r.Issues = []*analysis.Issue{{ID: "finding", Targets: []analysis.SQLTarget{{TableID: "missing", BindingStatus: "BOUND"}}}}
	if err := CheckPublicReferences(r); err == nil {
		t.Fatal("dangling issue target accepted")
	}
}

func TestAnalysisErrorsDoNotInferFaultsFromExpectedOutcomes(t *testing.T) {
	var invalid any
	syntax := json.Unmarshal([]byte("{"), &invalid)
	for _, tc := range []struct {
		err  error
		want string
	}{{nil, "none"}, {fmt.Errorf("execute EXPLAIN failed: %w", PermissionDenied), "explain.permission"}, {fmt.Errorf("execute EXPLAIN failed: %w", context.Canceled), "explain.canceled"}, {fmt.Errorf("execute EXPLAIN failed: %w", context.DeadlineExceeded), "explain.deadline"}, {fmt.Errorf("execute EXPLAIN failed: %w", syntax), "explain.malformed"}} {
		if got := AnalysisError(tc.err); got != tc.want {
			t.Fatalf("error classification=%q, want %q", got, tc.want)
		}
	}
	if got := AnalysisError(PermissionDenied); got == "explain.permission" {
		t.Fatal("unattributed permission failure was assigned to EXPLAIN")
	}
}
