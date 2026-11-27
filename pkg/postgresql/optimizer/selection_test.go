package optimizer

import (
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestRuleSelectionDisabledAdvicePreservesIssue(t *testing.T) {
	statement, err := parser.Parse("SELECT * FROM users")
	if err != nil {
		t.Fatal(err)
	}
	for _, selected := range []struct {
		name  string
		rules []string
	}{{"default", nil}, {"parent", []string{"PG.SELECT_STAR"}}, {"subrule", []string{"PG.SELECT_STAR.EXPLICIT_COLUMNS"}}} {
		for _, disabled := range []string{"", "PG.SELECT_STAR.EXPLICIT_COLUMNS", "PG.SELECT_STAR", "PG"} {
			t.Run(selected.name+"/disabled="+disabled, func(t *testing.T) {
				policy := DefaultRulePolicy()
				if disabled != "" {
					policy.DisabledRules[disabled] = true
				}
				registry, err := NewDefaultRegistryWithPolicies(policy, analysis.DefaultDiagnosticPolicy()).WithRuleSelection(selected.rules)
				if err != nil {
					t.Fatal(err)
				}
				issues := registry.Analyze(&AnalyzeContext{Statement: statement, Language: "en"})
				var star *analysis.Issue
				noWhere := 0
				for _, issue := range issues {
					if issue.Rule == "PG.SELECT_STAR" {
						star = issue
						continue
					}
					if issue.Rule != "PG.SELECT_WITHOUT_WHERE" || issue.Source != analysis.IssueSourceAST || issue.Severity != analysis.SeverityWarning || issue.DescriptionRef == nil || issue.DescriptionRef.ID != selectWithoutWhereSyntaxMessage.ID {
						t.Fatalf("unexpected independent finding: %#v", issue)
					}
					noWhere++
				}
				wantNoWhere := boolCount(selected.rules == nil && disabled != "PG")
				if noWhere != wantNoWhere {
					t.Fatalf("unselected/disabled independent no-WHERE=%d want%d", noWhere, wantNoWhere)
				}
				if disabled == "PG.SELECT_STAR" || disabled == "PG" {
					if star != nil || len(issues) != wantNoWhere {
						t.Fatalf("disabled parent emitted issues: %+v", issues)
					}
					return
				}
				if len(issues) != 1+wantNoWhere || star == nil || star.Type != "SELECT_STAR" || star.Source != analysis.IssueSourceAST || star.Location == nil {
					t.Fatalf("verified Issue was removed or changed: %+v", issues)
				}
				want := []string{"PG.SELECT_STAR.EXPLICIT_COLUMNS"}
				if disabled != "" {
					want = nil
				}
				if got := selectedAdviceIDs(star); !reflect.DeepEqual(got, want) {
					t.Fatalf("suggestion IDs=%v want=%v", got, want)
				}
			})
		}
	}
}

func TestRuleSelectionFiltersOnlyDisabledOrUnselectedAdvice(t *testing.T) {
	rule := selectionFixtureRule()
	before, err := json.Marshal(rule.issues)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		selected []string
		disabled string
		want     []string
	}{
		{"default", nil, "PG.MULTI.BLOCK", []string{"PG.MULTI.A", "PG.MULTI.B", "PG.MULTI.BLOCKER"}},
		{"parent", []string{"PG.MULTI"}, "PG.MULTI.BLOCK", []string{"PG.MULTI.A", "PG.MULTI.B", "PG.MULTI.BLOCKER"}},
		{"one subrule", []string{"PG.MULTI.A"}, "", []string{"PG.MULTI.A"}},
		{"selected disabled", []string{"PG.MULTI.BLOCK"}, "PG.MULTI.BLOCK", nil},
		{"two subrules", []string{"PG.MULTI.A", "PG.MULTI.B"}, "PG.MULTI.B", []string{"PG.MULTI.A"}},
		{"parent plus subrule", []string{"PG.MULTI", "PG.MULTI.A"}, "PG.MULTI.BLOCK", []string{"PG.MULTI.A", "PG.MULTI.B", "PG.MULTI.BLOCKER"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := DefaultRulePolicy()
			if tc.disabled != "" {
				policy.DisabledRules[tc.disabled] = true
			}
			policyBefore := policy.Clone()
			base := newRegistry(policy, analysis.DefaultDiagnosticPolicy(), rule)
			registry, err := base.WithRuleSelection(tc.selected)
			if err != nil {
				t.Fatal(err)
			}
			issues := registry.Analyze(&AnalyzeContext{Statement: &parser.Statement{}})
			if len(issues) != 1 || issues[0].Rule != "PG.MULTI" || issues[0].Table != "users" || issues[0].Severity != analysis.SeverityWarning {
				t.Fatalf("filtering lost Issue evidence: %+v", issues)
			}
			if got := selectedAdviceIDs(issues[0]); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("advice IDs=%v want=%v", got, tc.want)
			}
			for _, suggestion := range issues[0].Suggestions {
				suggestion.Summary = "caller mutation"
				suggestion.Target.Relation = "caller mutation"
			}
			after, err := json.Marshal(rule.issues)
			if err != nil || string(after) != string(before) || !reflect.DeepEqual(policy, policyBefore) || !reflect.DeepEqual(base.rulePolicy.DisabledRules, policyBefore.DisabledRules) {
				t.Fatal("selection/filtering mutated source Issue or policy")
			}
		})
	}
}

func TestRuleSelectionConcurrentAdviceIsolation(t *testing.T) {
	rule := selectionFixtureRule()
	policy := DefaultRulePolicy()
	policy.DisabledRules["PG.MULTI.BLOCK"] = true
	base := newRegistry(policy, analysis.DefaultDiagnosticPolicy(), rule)
	var workers sync.WaitGroup
	for worker := 0; worker < 16; worker++ {
		workers.Add(1)
		go func(worker int) {
			defer workers.Done()
			name := "PG.MULTI.A"
			if worker%2 == 1 {
				name = "PG.MULTI.B"
			}
			names := []string{name}
			selected, err := base.WithRuleSelection(names)
			if err != nil {
				t.Error(err)
				return
			}
			names[0] = "caller mutation"
			for repeat := 0; repeat < 20; repeat++ {
				issues := selected.Analyze(&AnalyzeContext{Statement: &parser.Statement{}})
				if len(issues) != 1 || !reflect.DeepEqual(selectedAdviceIDs(issues[0]), []string{name}) {
					t.Errorf("selection leaked between requests: selected=%s issues=%+v", name, issues)
					return
				}
				issues[0].Suggestions[0].Target.Relation = "caller mutation"
			}
		}(worker)
	}
	workers.Wait()
	issues := base.Analyze(&AnalyzeContext{Statement: &parser.Statement{}})
	want := []string{"PG.MULTI.A", "PG.MULTI.B", "PG.MULTI.BLOCKER"}
	if len(issues) != 1 || !reflect.DeepEqual(selectedAdviceIDs(issues[0]), want) || rule.issues[0].Suggestions[0].Target.Relation != "users" || len(base.rulePolicy.DisabledRules) != 1 {
		t.Fatal("concurrent selection changed shared defaults or input evidence")
	}
}

type selectionTestRule struct {
	issues []*analysis.Issue
}

func (selectionTestRule) Name() string { return "PG.MULTI" }
func (selectionTestRule) SubRules() []string {
	return []string{"PG.MULTI.A", "PG.MULTI.B", "PG.MULTI.BLOCK", "PG.MULTI.BLOCKER"}
}
func (selectionTestRule) Requirements() Requirement                   { return RequiresAST }
func (r selectionTestRule) Analyze(*AnalyzeContext) []*analysis.Issue { return r.issues }

func selectionFixtureRule() selectionTestRule {
	issue := &analysis.Issue{Rule: "PG.MULTI", Type: "MULTI", Source: analysis.IssueSourceAST, Table: "users", Severity: analysis.SeverityWarning}
	for _, name := range (selectionTestRule{}).SubRules() {
		issue.Suggestions = append(issue.Suggestions, &analysis.Suggestion{ID: name, Summary: name, Type: analysis.SuggestionRewrite, Target: &analysis.RelationRef{Relation: "users"}})
	}
	// Duplicate diagnostics must not reintroduce filtered advice during merge.
	duplicate := *issue
	duplicate.Suggestions = []*analysis.Suggestion{nil, issue.Suggestions[2]}
	return selectionTestRule{issues: []*analysis.Issue{issue, &duplicate}}
}

func selectedAdviceIDs(issue *analysis.Issue) []string {
	var result []string
	for _, suggestion := range issue.Suggestions {
		if suggestion != nil {
			result = append(result, suggestion.ID)
		}
	}
	return result
}
