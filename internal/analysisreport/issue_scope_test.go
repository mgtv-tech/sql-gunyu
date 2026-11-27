package analysisreport

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisinput"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestIssueScopeIdentityAndPublicProjection(t *testing.T) {
	makeIssue := func(alias, path string) *analysisinput.Issue {
		return &analysisinput.Issue{Rule: "PG.SEQUENTIAL_SCAN", Type: "SEQUENTIAL_SCAN", Schema: "public", Table: "events", Source: analysis.IssueSourceExplain, Clause: "PLAN", Targets: []analysis.SQLTarget{{Alias: alias, PlanPath: path, BindingStatus: "UNRESOLVED"}}}
	}
	a, b := makeIssue("a", "0.0"), makeIssue("b", "0.1")
	a.Targets[0].Columns = []string{"id"}
	a.Targets[0].PredicateSources = []analysis.PredicateSource{{QueryBlockID: "qb:0", Clause: "WHERE", Location: analysis.Location{StartOffset: 7, EndOffset: 11}}}
	a.Targets[0].Location = &analysis.Location{StartOffset: 7, EndOffset: 11}
	wantTargets := analysisinput.CopyIssueTargets(a.Targets)
	if IssueID(a) == IssueID(b) {
		t.Fatal("self-join occurrences share a public issue ID")
	}
	before, _ := json.Marshal(a)
	in := &analysisinput.Result{Engine: analysis.EnginePostgreSQL, SQL: "SELECT a.id FROM events a JOIN events b ON a.id=b.id", Issues: []*analysisinput.Issue{b, a}, TablesAnalyzed: []analysis.RelationRef{{Schema: "public", Relation: "events"}}}
	in.Canonicalize()
	if len(in.Issues) != 2 {
		t.Fatal("canonicalization merged physical occurrences")
	}
	report := Build(in, "CONNECTED", analysis.RequestOptions{}, nil)
	if len(report.Issues) != 2 || len(report.Assessment.Evidence) != 2 {
		t.Fatalf("lost occurrence evidence: %+v", report.Issues)
	}
	scopes := map[string]string{}
	for _, issue := range report.Issues {
		if len(issue.Targets) != 1 || issue.Targets[0].TableID == "" || issue.Targets[0].BindingStatus != "BOUND" {
			t.Fatalf("missing explicit scoped target: %+v", issue)
		}
		scopes[issue.Targets[0].Alias] = issue.Targets[0].PlanPath
	}
	if !reflect.DeepEqual(scopes, map[string]string{"a": "0.0", "b": "0.1"}) {
		t.Fatalf("scopes=%v", scopes)
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if report.Assessment.NativePlan != nil {
		t.Fatal("a plan path must not fabricate a native plan object")
	}
	after, _ := json.Marshal(a)
	if string(before) != string(after) {
		t.Fatal("projector mutated producer facts")
	}
	// Targets intentionally do not serialize on the private legacy input, so
	// JSON equality alone cannot detect mutation or shared nested storage here.
	if !reflect.DeepEqual(a.Targets, wantTargets) {
		t.Fatal("projector mutated producer targets")
	}
	for _, issue := range report.Issues {
		if issue.Targets[0].Alias == "a" {
			issue.Targets[0].Columns[0] = "consumer mutation"
			issue.Targets[0].PredicateSources[0].BranchOrdinal = 9
			issue.Targets[0].Location.StartOffset = 0
		}
	}
	if !reflect.DeepEqual(a.Targets, wantTargets) {
		t.Fatal("public targets share producer columns/location storage")
	}
}

func TestIssueScopeLegacyIDUnchangedAndTargetOrderStable(t *testing.T) {
	old := &analysisinput.Issue{Rule: "where", Type: "SCAN", Schema: "db", Table: "t", Column: "id", Clause: "WHERE", Location: &analysis.Location{StartOffset: 7, EndOffset: 9}}
	want := analysis.SemanticID("issue", "where", "SCAN", "db", "t", "id", "WHERE", "7", "9")
	if IssueID(old) != want {
		t.Fatal("legacy producer identity changed")
	}
	old.Targets = []analysis.SQLTarget{{BindingStatus: "UNRESOLVED"}}
	if IssueID(old) != want {
		t.Fatal("unobserved scope changed legacy identity")
	}
	old.Targets = []analysis.SQLTarget{{Alias: "a", PlanPath: "0.0"}, {Alias: "b", PlanPath: "0.1"}}
	first := IssueID(old)
	old.Targets[0], old.Targets[1] = old.Targets[1], old.Targets[0]
	old.Description = "Chinese rendering must not affect identity"
	if IssueID(old) != first {
		t.Fatal("target order or localization changed identity")
	}
}

func TestIssueScopeEvidenceDoesNotInventUnrecordedObjects(t *testing.T) {
	table := analysis.SemanticID("table", string(analysis.EnginePostgreSQL), "public", "events")
	issue := &analysisinput.Issue{Rule: "PG.X", Type: "X", Schema: "public", Table: "events", Evidence: []analysis.EvidenceRef{{Kind: "TABLE", ObjectID: table}, {Kind: "FINDING", ObjectID: "unobserved"}}}
	report := Build(&analysisinput.Result{Engine: analysis.EnginePostgreSQL, Issues: []*analysisinput.Issue{issue}, TablesAnalyzed: []analysis.RelationRef{{Schema: "public", Relation: "events"}}}, "CONNECTED", analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ref := range report.Issues[0].Evidence {
		if ref.ObjectID == table {
			found = true
		}
		if ref.ObjectID == "unobserved" {
			t.Fatal("fabricated unrecorded evidence reference")
		}
	}
	if !found {
		t.Fatal("observed table evidence was lost")
	}
	if len(report.Assessment.Limitations) != 1 || report.Assessment.Limitations[0].Code != "EVIDENCE_REFERENCE_NOT_RECORDED" {
		t.Fatal("missing unrecorded evidence limitation")
	}
}
