package optimizer

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type stagedDependencyRule struct {
	calls map[string]int
}

func (r *stagedDependencyRule) Name() string               { return "custom_mixed" }
func (r *stagedDependencyRule) Requires() AnalyzerRequires { return RequiresAST }
func (r *stagedDependencyRule) SubRules() []string         { return checkNames(r.Checks()) }
func (r *stagedDependencyRule) Checks() []RuleCheck {
	return []RuleCheck{
		{Name: "syntax", Requires: RequiresAST},
		{Name: "schema", Requires: RequiresAST | RequiresMetadata},
		{Name: "plan", Requires: RequiresBoth},
	}
}
func (r *stagedDependencyRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	for _, check := range r.Checks() {
		if ctx.IsEnabled(r.Name() + "." + check.Name) {
			r.calls[check.Name]++
		}
	}
	return &RuleResult{Rule: r.Name()}
}

func TestRegisteredMixedRuleUsesDeclaredDependencies(t *testing.T) {
	rule := &stagedDependencyRule{calls: map[string]int{}}
	o := NewOptimizer()
	o.registry = NewRegistry()
	o.registry.RegisterRule(rule)
	p, err := o.PrepareAnalysis(context.Background(), "SELECT 1", "en")
	if err != nil {
		t.Fatal(err)
	}
	if rule.calls["syntax"] != 1 || rule.calls["schema"] != 0 || rule.calls["plan"] != 0 {
		t.Fatalf("offline calls = %v", rule.calls)
	}
	ctx := &AnalyzeContext{completedChecks: p.completedChecks}
	metadataLoads, explainLoads := 0, 0
	ctx.fetchTableFn = func() (map[relation.Key]*db.TableInfo, error) {
		metadataLoads++
		return map[relation.Key]*db.TableInfo{}, nil
	}
	ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
		explainLoads++
		return &explain.ExplainResult{}, nil
	}
	runConnectedRules(ctx, o.registry.executableRules())
	if metadataLoads != 1 || explainLoads != 1 {
		t.Fatalf("dependency loads: metadata=%d explain=%d", metadataLoads, explainLoads)
	}
	for _, name := range []string{"syntax", "schema", "plan"} {
		if rule.calls[name] != 1 {
			t.Errorf("%s calls = %d, want 1", name, rule.calls[name])
		}
	}
}

func TestRegisteredMixedRuleSkipsCompletedOrDisabledChecks(t *testing.T) {
	rule := &stagedDependencyRule{calls: map[string]int{}}
	r := NewRegistry()
	r.RegisterRule(rule)
	ctx := &AnalyzeContext{
		completedChecks: map[string]bool{"custom_mixed.syntax": true},
		EnabledRules:    map[string]bool{"custom_mixed.syntax": true},
	}
	ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
		t.Fatal("unselected EXPLAIN dependency was loaded")
		return nil, nil
	}
	if got := runConnectedRules(ctx, r.executableRules()); len(got) != 0 {
		t.Fatalf("completed selection ran %d rules", len(got))
	}
	ctx.EnabledRules = map[string]bool{"custom_mixed.schema": true}
	runConnectedRules(ctx, r.executableRules())
	if rule.calls["schema"] != 1 || rule.calls["syntax"] != 0 || rule.calls["plan"] != 0 {
		t.Fatalf("filtered calls = %v", rule.calls)
	}
	ctx.EnabledRules = map[string]bool{"custom_mixed": true}
	ctx.RulePolicy = &RulePolicy{DisabledRules: map[string]bool{"custom_mixed": true}}
	if got := runConnectedRules(ctx, r.executableRules()); len(got) != 0 {
		t.Fatal("disabled parent rule ran")
	}
}

func TestRuleCatalogUsesRegisteredCheckRequirements(t *testing.T) {
	want := map[string]AnalyzerRequires{
		"where_audit.compare_null":              RequiresAST,
		"where_audit.check_has_index":           RequiresAST | RequiresMetadata,
		"where_audit.check_index_val_type":      RequiresAST | RequiresMetadata,
		"where_audit.combine_index_leftmost":    RequiresAST | RequiresMetadata,
		"where_audit.index_invalid_op":          RequiresAST | RequiresMetadata,
		"join_static.on_not_index":              RequiresAST | RequiresMetadata,
		"join_static.on_col_type":               RequiresAST | RequiresMetadata,
		"join_static.on_col_charset":            RequiresAST | RequiresMetadata,
		"dml.insert_autoincrement":              RequiresAST | RequiresMetadata,
		"groupby_orderby.orderby_column_length": RequiresBoth | RequiresMetadata,
		"table_index.full_scan":                 RequiresExplain | RequiresMetadata,
		"join.no_index":                         RequiresExplain | RequiresMetadata,
		"join.full_scan":                        RequiresExplain | RequiresMetadata,
		"sort_group.filesort":                   RequiresExplain | RequiresMetadata,
		"sort_group.temp_table":                 RequiresExplain | RequiresMetadata,
		"subquery.dependent":                    RequiresExplain | RequiresMetadata,
		"subquery.materialize":                  RequiresExplain | RequiresMetadata,
		"subquery.to_join":                      RequiresExplain | RequiresMetadata,
		"subquery.not_in_null":                  RequiresAST | RequiresMetadata,
		"subquery.no_scalar_subquery":           RequiresAST,
		"subquery.max_nested":                   RequiresAST,
		"subquery.max_count":                    RequiresAST,
	}
	for _, descriptor := range DefaultRuleCatalog() {
		if requires, ok := want[descriptor.Name]; ok {
			if descriptor.Requires != requires {
				t.Errorf("%s requires %v, want %v", descriptor.Name, descriptor.Requires, requires)
			}
			delete(want, descriptor.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing catalog checks: %v", want)
	}
}

func TestLegacyRuleWithoutSubChecksRunsOnce(t *testing.T) {
	o := NewOptimizer()
	o.registry = NewRegistry()
	rule := opportunityOnlyTestRule{result: &RuleResult{Rule: "opportunity_test"}}
	o.registry.RegisterRule(rule)
	p, err := o.PrepareAnalysis(context.Background(), "SELECT 1", "en")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.results) != 1 || !p.completedChecks[rule.Name()] {
		t.Fatal("legacy rule did not complete offline")
	}
	if got := runConnectedRules(&AnalyzeContext{completedChecks: p.completedChecks}, o.registry.executableRules()); len(got) != 0 {
		t.Fatal("completed legacy rule ran again")
	}
}
