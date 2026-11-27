package postgresqltestworkload_test

import (
	"reflect"
	"testing"

	workload "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/mysqlfixture"
)

func TestAuditObservationKeepsIssueAndSQLIdentity(t *testing.T) {
	sqlText := `CREATE INDEX idx_users_city ON fixture.users (city)`
	report := &analysis.AnalyzeResult{Issues: []*analysis.Issue{{ID: "users", Rule: "PG.SEQUENTIAL_SCAN", Code: "SEQUENTIAL_SCAN", Table: "users", Severity: analysis.SeverityWarning, Title: analysis.Message{Text: "observed title"}, Description: analysis.Message{Text: "observed detail"}, Targets: []analysis.SQLTarget{{QueryBlockID: "qb-2", ReferenceID: "alias-u", Columns: []string{"city"}}}}, {ID: "orders", Code: "DML_WITHOUT_WHERE", Table: "orders"}}, Recommendations: []analysis.Recommendation{{IssueIDs: []string{"users"}, Actions: []analysis.RecommendedAction{{Kind: "INDEX", Execution: analysis.ActionExecution{Availability: "AVAILABLE", SQL: sqlText}}}}, {IssueIDs: []string{"other"}, Actions: []analysis.RecommendedAction{{Kind: "INDEX", Execution: analysis.ActionExecution{Availability: "AVAILABLE", SQL: "CREATE INDEX unrelated ON other(id)"}}}}}}
	got, err := workload.ObserveIssues(report)
	if err != nil || len(got) != 2 {
		t.Fatalf("observations=%+v error=%v", got, err)
	}
	if got[0].Rule != "PG.SEQUENTIAL_SCAN" || got[0].Code != "SEQUENTIAL_SCAN" || got[0].Table != "users" || got[0].Title != "observed title" || got[0].Description != "observed detail" || got[0].Severity != analysis.SeverityWarning || !reflect.DeepEqual(got[0].IndexSQL, []string{sqlText}) || got[0].Targets[0].QueryBlockID != "qb-2" || got[0].Targets[0].ReferenceID != "alias-u" || got[1].Table != "orders" || len(got[1].IndexSQL) != 0 {
		t.Fatalf("ownership/fields changed: %+v", got)
	}
	got[0].Targets[0].Columns[0] = "changed"
	if report.Issues[0].Targets[0].Columns[0] != "city" {
		t.Fatal("observation shares mutable columns")
	}
	for _, availability := range []string{"ADVISORY_ONLY", "UNAVAILABLE", ""} {
		report.Recommendations[0].Actions[0].Execution.Availability = availability
		got, err = workload.ObserveIssues(report)
		if err != nil || len(got[0].IndexSQL) != 0 {
			t.Fatal("advisory action became executable SQL")
		}
	}
	if got, err := workload.ObserveIssues(nil); err != nil || got != nil {
		t.Fatal("nil report fabricated observations")
	}
	report.Issues = append(report.Issues, nil)
	if _, err := workload.ObserveIssues(report); err == nil {
		t.Fatal("nil issue accepted")
	}
}

func TestPublicIssueObservationRejectsNil(t *testing.T) {
	if _, err := mysqlfixture.PublicIssues([]*analysis.Issue{nil}); err == nil {
		t.Fatal("nil public/internal PG issue accepted")
	}
	issue := &analysis.Issue{ID: "finding", Rule: "PG.SELECT_STAR", Code: "SELECT_STAR", Title: analysis.Message{Text: "public title"}, Description: analysis.Message{Text: "public detail"}, Targets: []analysis.SQLTarget{{QueryBlockID: "qb-2", Columns: []string{"city"}}}}
	views, err := mysqlfixture.PublicIssues([]*analysis.Issue{issue})
	if err != nil || len(views) != 1 || views[0]["title"] != "public title" || views[0]["description"] != "public detail" || views[0]["query_block"] != "qb-2" || !reflect.DeepEqual(views[0]["columns"], []string{"city"}) {
		t.Fatalf("public view changed: %v %v", views, err)
	}
}

func TestPhysicalDesignObservationRequiresUniqueIdentity(t *testing.T) {
	r := &analysis.AnalyzeResult{Assessment: analysis.AssessmentReport{Evaluations: []analysis.EvaluationReport{{ID: "rewrite", Kind: "REWRITE"}, {ID: "design", Kind: "PHYSICAL_DESIGN", Decision: analysis.DecisionRecord{ReasonCode: "EVALUATED_IMPROVED"}}}}}
	if got := workload.PhysicalDesignEvaluation(r); got == nil || got.ID != "design" || got.Decision.ReasonCode != "EVALUATED_IMPROVED" {
		t.Fatal("unique physical evidence lost")
	}
	r.Assessment.Evaluations = append(r.Assessment.Evaluations, analysis.EvaluationReport{ID: "other", Kind: "PHYSICAL_DESIGN"})
	if workload.PhysicalDesignEvaluation(r) != nil || workload.PhysicalDesignEvaluation(nil) != nil {
		t.Fatal("ambiguous or nil evidence accepted")
	}
	r.Recommendations = []analysis.Recommendation{{Validation: analysis.RecommendationValidation{ModelComparison: analysis.ValidationRecord{EvaluationID: "design"}}}}
	if got := workload.PhysicalDesignEvaluation(r); got == nil || got.ID != "design" {
		t.Fatal("recommendation evidence identity ignored")
	}
	r.Recommendations[0].Validation.ModelComparison.EvaluationID = "missing"
	if workload.PhysicalDesignEvaluation(r) != nil {
		t.Fatal("dangling identity fell back to arbitrary plan")
	}
}
