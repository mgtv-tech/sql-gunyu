package postgresql

import (
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type distinctAdviceRegressionRule struct{ issues []*analysis.Issue }

func (distinctAdviceRegressionRule) Name() string       { return "PG.TEST" }
func (distinctAdviceRegressionRule) SubRules() []string { return nil }
func (distinctAdviceRegressionRule) Requirements() optimizer.Requirement {
	return optimizer.RequiresAST
}
func (r distinctAdviceRegressionRule) Analyze(*optimizer.AnalyzeContext) []*analysis.Issue {
	return r.issues
}

// The registry now retains independent advice when duplicate findings merge.
// Those retained suggestions must also have distinct public object identities.
func TestMergedDistinctAdvicePublicReferences(t *testing.T) {
	statement, err := parser.Parse("SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh"} {
		t.Run(lang, func(t *testing.T) {
			var first []byte
			for _, summaries := range [][]string{{"first", "duplicate"}, {"duplicate", "first"}, {"first", "duplicate", "first"}} {
				var source []*analysis.Issue
				for _, summary := range summaries {
					source = append(source, &analysis.Issue{Rule: "PG.TEST", Type: "TEST", Severity: analysis.SeverityWarning, Suggestions: []*analysis.Suggestion{{Type: analysis.SuggestionRewrite, Summary: summary, Priority: 9}}})
				}
				issues := optimizer.NewRegistry(distinctAdviceRegressionRule{source}).Analyze(&optimizer.AnalyzeContext{Statement: statement, Language: lang})
				if len(issues) != 1 || len(issues[0].Suggestions) != 2 {
					t.Fatalf("registry discarded independent advice: %+v", issues)
				}
				report := (&AnalysisAgent{}).buildReport(&analysis.Result{Engine: analysis.EnginePostgreSQL, Language: lang, SQL: "SELECT 1", Status: analysis.AnalysisStatusComplete, Issues: issues}, "STATIC", analysis.RequestOptions{})
				if err := report.ValidateReferences(); err != nil {
					t.Fatal(err)
				}
				if len(report.Assessment.Candidates) != 2 || len(report.Recommendations) != 2 {
					t.Fatal("public projection discarded distinct advice")
				}
				var got []string
				for _, suggestion := range report.Issues[0].Suggestions {
					got = append(got, suggestion.Summary)
					if suggestion.Action != nil {
						t.Fatal("identity fix released unrecorded executable SQL")
					}
				}
				sort.Strings(got)
				if !reflect.DeepEqual(got, []string{"duplicate", "first"}) {
					t.Fatalf("advice content=%v", got)
				}
				raw, err := json.Marshal(report)
				if err != nil {
					t.Fatal(err)
				}
				var restored analysis.AnalyzeResult
				if err := json.Unmarshal(raw, &restored); err != nil {
					t.Fatal(err)
				}
				if err := restored.ValidateReferences(); err != nil {
					t.Fatal(err)
				}
				var restoredSummaries []string
				for _, suggestion := range restored.Issues[0].Suggestions {
					restoredSummaries = append(restoredSummaries, suggestion.Summary)
				}
				sort.Strings(restoredSummaries)
				if !reflect.DeepEqual(got, restoredSummaries) {
					t.Fatalf("wire round trip discarded advice: %v", restoredSummaries)
				}
				if first == nil {
					first = raw
				} else if string(first) != string(raw) {
					t.Fatal("registration order or repetition changed public JSON")
				}
			}
		})
	}
}

func TestDuplicateProducerAdvicePublicReferences(t *testing.T) {
	low := &analysis.Suggestion{ID: "same", Summary: "review", Priority: 1}
	high := &analysis.Suggestion{ID: "same", Summary: "review", Priority: 9}
	var first []byte
	for _, suggestions := range [][]*analysis.Suggestion{{low, high}, {high, low}, {low, high, high}} {
		facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, Language: "en", SQL: "SELECT 1", Status: analysis.AnalysisStatusComplete, Issues: []*analysis.Issue{{Rule: "PG.TEST", Type: "TEST", Suggestions: suggestions}}}
		before, _ := json.Marshal(facts)
		report := (&AnalysisAgent{}).buildReport(facts, "STATIC", analysis.RequestOptions{})
		if err := report.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(report.Issues[0].Suggestions) != 1 || report.Issues[0].Suggestions[0].Priority != 9 || len(report.Recommendations) != 1 {
			t.Fatalf("duplicate advice leaked: %+v", report.Issues[0].Suggestions)
		}
		after, _ := json.Marshal(facts)
		if string(before) != string(after) {
			t.Fatal("report projection mutated producer advice")
		}
		raw, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = raw
		} else if string(first) != string(raw) {
			t.Fatal("duplicate producer order changed public JSON")
		}
	}
}

func TestMergedDifferentDDLHasDistinctPublicCandidates(t *testing.T) {
	statement, err := parser.Parse("SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	makeIssue := func(ddl string) *analysis.Issue {
		return &analysis.Issue{Rule: "PG.TEST", Type: "TEST", Source: analysis.IssueSourceAST, Suggestions: []*analysis.Suggestion{{
			ID: "same", Type: analysis.SuggestionIndex, Summary: "Review an index",
			Action: &analysis.Action{Type: analysis.ActionSQL, SQL: ddl},
		}}}
	}
	first := makeIssue("CREATE INDEX ON items (a)")
	second := makeIssue("CREATE INDEX ON items (b)")
	var previous []byte
	for _, issues := range [][]*analysis.Issue{{first, second}, {second, first, second}} {
		coordinated := optimizer.NewRegistry(distinctAdviceRegressionRule{issues}).Analyze(&optimizer.AnalyzeContext{Statement: statement})
		report := (&AnalysisAgent{}).buildReport(&analysis.Result{
			Engine: analysis.EnginePostgreSQL, Language: "en", SQL: "SELECT 1", Status: analysis.AnalysisStatusComplete, Issues: coordinated,
		}, "STATIC", analysis.RequestOptions{})
		if err := report.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(report.Assessment.Candidates) != 2 || len(report.Recommendations) != 2 {
			t.Fatalf("distinct actions lost: %+v", report.Assessment.Candidates)
		}
		wire, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		if previous != nil && string(wire) != string(previous) {
			t.Fatal("input order or duplicate changed the public report")
		}
		previous = wire
	}
}
