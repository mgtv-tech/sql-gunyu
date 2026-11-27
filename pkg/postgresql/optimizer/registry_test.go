package optimizer

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestDynamicPlanRulesPositiveNegativeAndSemanticFields(t *testing.T) {
	seqPlan := planWithRoot(t, `{
      "Node Type":"Seq Scan", "Schema":"public", "Relation Name":"events", "Alias":"e",
      "Startup Cost":0, "Total Cost":120, "Plan Rows":5000, "Plan Width":32,
      "Filter":"(tenant_id = 7)"
    }`)
	issues := NewDefaultRegistry().Analyze(&AnalyzeContext{Plan: seqPlan, Language: "en"})
	if len(issues) != 1 {
		t.Fatalf("seq issues=%#v", issues)
	}
	issue := issues[0]
	if issue.Rule != "PG.SEQUENTIAL_SCAN" || issue.Source != analysis.IssueSourceExplain || issue.Category != "PERFORMANCE" || issue.Type != "SEQUENTIAL_SCAN" || issue.Severity != analysis.SeverityWarning || issue.Clause != "PLAN" || issue.Schema != "public" || issue.Table != "events" {
		t.Fatalf("semantic fields=%#v", issue)
	}

	indexPlan := planWithRoot(t, `{
      "Node Type":"Index Scan", "Schema":"public", "Relation Name":"events", "Alias":"e",
      "Index Name":"events_tenant_idx", "Startup Cost":0.3, "Total Cost":8,
      "Plan Rows":5, "Plan Width":32, "Index Cond":"(tenant_id = 7)"
    }`)
	if got := NewDefaultRegistry().Analyze(&AnalyzeContext{Plan: indexPlan, Language: "en"}); len(got) != 0 {
		t.Fatalf("index scan false positive=%#v", got)
	}

	sortPlan := planWithRoot(t, `{
      "Node Type":"Sort", "Startup Cost":100, "Total Cost":140, "Plan Rows":20000, "Plan Width":64,
      "Sort Key":["created_at DESC"],
      "Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"events","Alias":"events","Startup Cost":0,"Total Cost":80,"Plan Rows":20000,"Plan Width":64}]
    }`)
	got := NewDefaultRegistry().Analyze(&AnalyzeContext{Plan: sortPlan, Language: "en"})
	if rules(got)["PG.EXPLICIT_SORT"] != 1 || rules(got)["PG.SEQUENTIAL_SCAN"] != 1 {
		t.Fatalf("sort/scan issues=%#v", got)
	}
}

func TestRegistryDeduplicatesAndSortsIndependentOfRegistrationOrder(t *testing.T) {
	issueA := &analysis.Issue{Rule: "PG.A", Source: analysis.IssueSourceExplain, Category: "PERFORMANCE", Type: "A", Severity: analysis.SeverityWarning, Table: "a", Description: analysis.Message{Text: "a"}}
	issueB := &analysis.Issue{Rule: "PG.B", Source: analysis.IssueSourceExplain, Category: "PERFORMANCE", Type: "B", Severity: analysis.SeverityWarning, Table: "b", Description: analysis.Message{Text: "b"}}
	left := NewRegistry(staticRule{name: "z", issues: []*analysis.Issue{issueB, issueA}}, staticRule{name: "a", issues: []*analysis.Issue{issueA}})
	right := NewRegistry(staticRule{name: "a", issues: []*analysis.Issue{issueA}}, staticRule{name: "z", issues: []*analysis.Issue{issueA, issueB}})
	ctx := &AnalyzeContext{Statement: &parser.Statement{}}
	leftIssues := left.Analyze(ctx)
	rightIssues := right.Analyze(ctx)
	if !reflect.DeepEqual(leftIssues, rightIssues) || len(leftIssues) != 2 || leftIssues[0].Rule != "PG.A" {
		t.Fatalf("unstable dedup\nleft: %#v\nright:%#v", leftIssues, rightIssues)
	}
}

func TestFinalizeIssuesAppliesTypeOverridesAfterDeduplication(t *testing.T) {
	first := &analysis.Issue{
		Rule: "PG.TEST", Type: "TEST", Severity: analysis.SeverityWarning,
		Suggestions: []*analysis.Suggestion{{Type: analysis.SuggestionRewrite, Summary: "first", Priority: 1}},
	}
	duplicate := &analysis.Issue{
		Rule: "PG.TEST", Type: "TEST", Severity: analysis.SeverityInfo,
		Suggestions: []*analysis.Suggestion{{Type: analysis.SuggestionRewrite, Summary: "duplicate", Priority: 2}},
	}
	rules := DefaultRulePolicy()
	rules.PriorityOverrides["PG.TEST"] = 3
	rules.PriorityOverrides["TEST"] = 9
	issues := finalizeIssues([]*analysis.Issue{first, duplicate}, rules, analysis.SeverityPolicy{Overrides: map[string]analysis.Severity{
		"PG.TEST": analysis.SeverityInfo,
		"TEST":    analysis.SeverityCritical,
	}})
	if len(issues) != 1 || len(issues[0].Suggestions) != 2 || issues[0].Suggestions[0].Priority != 9 || issues[0].Suggestions[1].Priority != 9 || issues[0].Severity != analysis.SeverityCritical {
		t.Fatalf("post-dedup overrides = %#v", issues)
	}
}

func TestDefaultRegistryRuleInventoryIsUniqueAndEvidenceScoped(t *testing.T) {
	registry := NewDefaultRegistry()
	if registry == nil || len(registry.rules) != 144 {
		t.Fatalf("default registry has %d rules, want 144", len(registry.rules))
	}
	counts := map[Requirement]int{}
	seen := make(map[string]struct{}, len(registry.rules))
	for _, rule := range registry.rules {
		if rule == nil || rule.Name() == "" {
			t.Fatalf("invalid rule=%#v", rule)
		}
		if _, duplicate := seen[rule.Name()]; duplicate {
			t.Fatalf("duplicate default rule %q", rule.Name())
		}
		seen[rule.Name()] = struct{}{}
		counts[rule.Requirements()]++
	}
	if counts[RequiresAST] != 75 || counts[RequiresMetadata] != 28 || counts[RequiresExplain] != 24 || counts[RequiresBoth] != 17 {
		t.Fatalf("requirement counts=%#v", counts)
	}
}

func TestAdditionalPlanRulesPositiveNegativeBoundaryAndTranslations(t *testing.T) {
	tests := []struct {
		name     string
		rule     string
		positive string
		boundary string
	}{
		{
			name: "large aggregate", rule: "PG.LARGE_AGGREGATION",
			positive: `{"Node Type":"Aggregate","Plan Rows":100,"Total Cost":500,"Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"events","Plan Rows":10000,"Total Cost":400}]}`,
			boundary: `{"Node Type":"Aggregate","Plan Rows":100,"Total Cost":500,"Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"events","Plan Rows":999,"Total Cost":400}]}`,
		},
		{
			name: "large materialize", rule: "PG.LARGE_MATERIALIZATION",
			positive: `{"Node Type":"Materialize","Plan Rows":10000,"Total Cost":700,"Plans":[{"Node Type":"Index Scan","Schema":"public","Relation Name":"events","Index Name":"events_id_idx","Plan Rows":10000,"Total Cost":600}]}`,
			boundary: `{"Node Type":"Materialize","Plan Rows":999,"Total Cost":700}`,
		},
		{
			name: "high cost subplan", rule: "PG.HIGH_COST_SUBPLAN",
			positive: `{"Node Type":"Result","Plan Rows":1,"Total Cost":1200,"Plans":[{"Node Type":"Index Scan","Parent Relationship":"SubPlan","Schema":"public","Relation Name":"events","Index Name":"events_id_idx","Plan Rows":1,"Total Cost":1001}]}`,
			boundary: `{"Node Type":"Result","Plan Rows":1,"Total Cost":1000,"Plans":[{"Node Type":"Index Scan","Parent Relationship":"SubPlan","Schema":"public","Relation Name":"events","Index Name":"events_id_idx","Plan Rows":1,"Total Cost":1000}]}`,
		},
		{
			name: "large CTE scan", rule: "PG.LARGE_CTE_SCAN",
			positive: `{"Node Type":"CTE Scan","CTE Name":"recent","Alias":"recent","Plan Rows":1000,"Total Cost":200}`,
			boundary: `{"Node Type":"CTE Scan","CTE Name":"recent","Alias":"recent","Plan Rows":999,"Total Cost":200}`,
		},
		{
			name: "high nested loop", rule: "PG.HIGH_NESTED_LOOP",
			positive: `{"Node Type":"Nested Loop","Plan Rows":10000,"Total Cost":800}`,
			boundary: `{"Node Type":"Nested Loop","Plan Rows":999,"Total Cost":800}`,
		},
	}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			positivePlan := planWithRoot(t, tt.positive)
			english := NewDefaultRegistry().Analyze(&AnalyzeContext{Plan: positivePlan, Language: "en", Catalog: catalog})
			chinese := NewDefaultRegistry().Analyze(&AnalyzeContext{Plan: positivePlan, Language: "zh-CN", Catalog: catalog})
			enIssue, zhIssue := findIssueByRule(english, tt.rule), findIssueByRule(chinese, tt.rule)
			if enIssue == nil || zhIssue == nil || enIssue.Source != analysis.IssueSourceExplain || enIssue.Description.Text == "" || enIssue.Description.Text == zhIssue.Description.Text {
				t.Fatalf("English=%#v Chinese=%#v", enIssue, zhIssue)
			}
			boundaryPlan := planWithRoot(t, tt.boundary)
			if issue := findIssueByRule(NewDefaultRegistry().Analyze(&AnalyzeContext{Plan: boundaryPlan, Language: "en", Catalog: catalog}), tt.rule); issue != nil {
				t.Fatalf("boundary issue=%#v", issue)
			}
		})
	}
}

func findIssueByRule(issues []*analysis.Issue, rule string) *analysis.Issue {
	for _, issue := range issues {
		if issue != nil && issue.Rule == rule {
			return issue
		}
	}
	return nil
}

type staticRule struct {
	name   string
	issues []*analysis.Issue
}

func (rule staticRule) Name() string                              { return rule.name }
func (staticRule) SubRules() []string                             { return nil }
func (staticRule) Requirements() Requirement                      { return RequiresAST }
func (rule staticRule) Analyze(*AnalyzeContext) []*analysis.Issue { return rule.issues }

func planWithRoot(t *testing.T, root string) *explain.NativePlan {
	t.Helper()
	raw := []byte(`[{"Plan":` + root + `}]`)
	if !json.Valid(raw) {
		t.Fatalf("invalid test plan JSON: %s", raw)
	}
	plan, err := explain.Decode(raw, "17.2")
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func rules(issues []*analysis.Issue) map[string]int {
	result := make(map[string]int)
	for _, issue := range issues {
		result[issue.Rule]++
	}
	return result
}
