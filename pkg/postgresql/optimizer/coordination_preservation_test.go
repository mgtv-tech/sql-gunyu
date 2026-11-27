package optimizer

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestCoordinatorNoActionPreservesOriginalSet(t *testing.T) {
	style := &analysis.Issue{Rule: "PG.SELECT_STAR", Type: "SELECT_STAR", Severity: analysis.SeverityNotice, Table: "users"}
	dml := &analysis.Issue{Rule: "PG.DML_WITHOUT_WHERE", Type: "DML_WITHOUT_WHERE", Severity: analysis.SeverityWarning, Table: "users"}
	original := []*analysis.Issue{style, dml}
	before, _ := json.Marshal(original)
	got := coordinateDiagnosticIssues(nil, original)
	if len(got) != 2 || got[0] != style || got[1] != dml {
		t.Fatal("no-action coordination changed the original issue set")
	}
	after, _ := json.Marshal(original)
	if string(after) != string(before) {
		t.Fatal("no-action coordination mutated input")
	}
}

func TestCoordinatorPreservesUnrelatedIssues(t *testing.T) {
	ctx := whereIndexContext(t, `SELECT id FROM events WHERE abs(id)=7`, catalogTestIndex("btree", "id"))
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(abs(id) = 7)"}}}}
	issues := predicateExpressionRule{}.Analyze(ctx)
	issues = append(issues, (sequentialScanRule{minimumRows: 1000}).Analyze(ctx)...)
	deferred := []*analysis.Issue{
		{Rule: "PG.SELECT_STAR", Type: "SELECT_STAR", Severity: analysis.SeverityNotice},
		{Rule: "PG.DML_WITHOUT_WHERE", Type: "DML_WITHOUT_WHERE", Severity: analysis.SeverityWarning},
		{Rule: "PG.RECURSIVE_CTE_WITHOUT_GUARD", Type: "RECURSIVE_CTE_WITHOUT_GUARD", Severity: analysis.SeverityNotice},
	}
	before, _ := json.Marshal(deferred)
	issues = append(issues, deferred...)
	got := coordinateDiagnosticIssues(ctx, issues)
	if len(got) != 4 || got[0].Rule != "PG.PREDICATE_EXPRESSION" || got[0].DescriptionRef == nil || got[0].DescriptionRef.ID != predicateObservedScanMessage.ID {
		t.Fatalf("fixture did not perform real causal coordination: %+v", got)
	}
	if !reflect.DeepEqual(got[1:], deferred) {
		t.Fatal("unrelated style/DML/CTE issues changed during coordination")
	}
	for i := range deferred {
		if got[i+1] != deferred[i] {
			t.Fatal("unrelated producer issue was replaced")
		}
	}
	after, _ := json.Marshal(deferred)
	if string(before) != string(after) {
		t.Fatal("coordination mutated unrelated facts")
	}
}

func TestEachNegationAndLeadingLike(t *testing.T) {
	const sqlText = `SELECT * FROM users WHERE name LIKE '%a%' AND status NOT IN (1, 2) AND city NOT LIKE 'x%'`
	statement, err := parser.Parse(sqlText)
	if err != nil {
		t.Fatal(err)
	}
	got := NewRegistry(leadingWildcardLikeRule{}, negativePredicateRule{}).Analyze(&AnalyzeContext{Statement: statement, Language: "en"})
	if !reflect.DeepEqual(rules(got), map[string]int{"PG.LEADING_WILDCARD_LIKE": 1, "PG.NEGATIVE_PREDICATE": 2}) {
		t.Fatalf("individual predicate diagnostics lost: %v", rules(got))
	}
	columns := map[string]int{}
	for _, issue := range got {
		columns[issue.Column]++
		if issue.Source != analysis.IssueSourceAST || issue.Clause != "WHERE" || issue.Location == nil || issue.DescriptionRef == nil || issue.DescriptionRef.ID == "" {
			t.Fatalf("predicate ownership/message evidence lost: %+v", issue)
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion.Action != nil {
				t.Fatal("pattern advice must not execute a NULL-sensitive rewrite")
			}
		}
	}
	if !reflect.DeepEqual(columns, map[string]int{"name": 1, "status": 1, "city": 1}) {
		t.Fatalf("predicates merged across columns: %v", columns)
	}
}
