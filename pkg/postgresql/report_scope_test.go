package postgresql

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestDiagnosticCoordinatorPublicOccurrenceScope(t *testing.T) {
	facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, SQL: "SELECT a.id FROM events a JOIN events b ON a.id=b.id", Language: "en", TablesAnalyzed: []analysis.RelationRef{{Schema: "public", Relation: "events"}}}
	for i, alias := range []string{"a", "b"} {
		path := []string{"0.0", "0.1"}[i]
		facts.Issues = append(facts.Issues, &analysis.Issue{Rule: "PG.SEQUENTIAL_SCAN", Type: "SEQUENTIAL_SCAN", Source: analysis.IssueSourceExplain, Schema: "public", Table: "events", Clause: "PLAN", Targets: []analysis.SQLTarget{{Alias: alias, PlanPath: path, BindingStatus: "UNRESOLVED"}}, Description: analysis.PlainMessage("sequential scan")})
	}
	before, _ := json.Marshal(facts)
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if len(report.Issues) != 2 || report.Issues[0].ID == report.Issues[1].ID {
		t.Fatalf("public self-join scopes collapsed: %+v", report.Issues)
	}
	got := map[string]string{}
	for _, issue := range report.Issues {
		if len(issue.Targets) != 1 {
			t.Fatal("target scope missing")
		}
		got[issue.Targets[0].Alias] = issue.Targets[0].PlanPath
	}
	if !reflect.DeepEqual(got, map[string]string{"a": "0.0", "b": "0.1"}) {
		t.Fatalf("public scopes=%v", got)
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if report.Assessment.NativePlan != nil || report.Context.Recording.Status == analysis.AnalysisStatusComplete {
		t.Fatal("scope must not invent unobserved native plan or complete execution recording")
	}
	after, _ := json.Marshal(facts)
	if string(before) != string(after) {
		t.Fatal("report projection mutated shared issue facts")
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded analysis.AnalyzeResult
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if decoded.Issues[0].ID != report.Issues[0].ID || decoded.Issues[1].ID != report.Issues[1].ID {
		t.Fatal("public serialization lost stable occurrence identity")
	}
}
