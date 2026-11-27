package optimizer

import (
	"context"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

type migrationMixedRule struct {
	checks []RuleCheck
	t      *testing.T
}

func (migrationMixedRule) Name() string              { return "CUSTOM.MIXED" }
func (migrationMixedRule) SubRules() []string        { return []string{"CUSTOM.MIXED.advice"} }
func (migrationMixedRule) Requirements() Requirement { return RequiresAST }
func (r migrationMixedRule) Checks() []RuleCheck     { return r.checks }
func (r migrationMixedRule) Analyze(*AnalyzeContext) []*analysis.Issue {
	r.t.Fatal("mixed parent Analyze must not run in addition to executable checks")
	return nil
}

func migrationMixedRegistry(t *testing.T, calls map[string]int) *Registry {
	t.Helper()
	rule := migrationMixedRule{t: t}
	for _, spec := range []struct {
		name     string
		requires Requirement
	}{{"syntax", RequiresAST}, {"schema", RequiresMetadata}, {"plan", RequiresBoth}} {
		spec := spec
		rule.checks = append(rule.checks, RuleCheck{Name: spec.name, Requires: spec.requires, Analyze: func(ctx *AnalyzeContext) []*analysis.Issue {
			calls[spec.name]++
			if !requirementAvailable(spec.requires, ctx) {
				t.Fatal("callback scheduled before dependency")
			}
			return []*analysis.Issue{{Rule: "CUSTOM.MIXED." + spec.name, Type: spec.name, Severity: analysis.SeverityNotice}}
		}})
	}
	registry := NewRegistry(rule)
	if err := registry.Validate(); err != nil {
		t.Fatal(err)
	}
	return registry
}

func TestRegisteredMixedCheckDependencies(t *testing.T) {
	calls := map[string]int{}
	registry := migrationMixedRegistry(t, calls)
	ctx := notInCatalogContext(t, "SELECT id FROM accounts")
	p, err := registry.PrepareAnalysis(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, map[string]int{"syntax": 1}) || len(p.StaticFacts()) != 1 {
		t.Fatalf("offline checks=%v", calls)
	}
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", Relation: "accounts"}}
	issues, err := p.Continue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, map[string]int{"syntax": 1, "schema": 1, "plan": 1}) || len(issues) != 3 {
		t.Fatalf("continued checks=%v issues=%#v", calls, issues)
	}
	want := map[string]Requirement{"CUSTOM.MIXED": RequiresAST, "CUSTOM.MIXED.syntax": RequiresAST, "CUSTOM.MIXED.schema": RequiresMetadata, "CUSTOM.MIXED.plan": RequiresBoth}
	for _, d := range registry.Catalog() {
		if requirement, ok := want[d.Name]; !ok || requirement != d.Requires {
			t.Fatalf("mixed catalog=%#v", d)
		}
		delete(want, d.Name)
	}
	if len(want) != 0 {
		t.Fatalf("catalog missing checks=%v", want)
	}
	if _, err := registry.WithRuleSelection([]string{"CUSTOM.MIXED.advice"}); err == nil {
		t.Fatal("ordinary advice name was treated as an executable check")
	}
}

func TestRegisteredMixedCheckSelectionAndCompletion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		selected []string
		disabled string
		want     map[string]int
	}{
		{"parent", []string{"CUSTOM.MIXED"}, "", map[string]int{"syntax": 1, "schema": 1, "plan": 1}},
		{"only completed syntax", []string{"CUSTOM.MIXED.syntax"}, "", map[string]int{"syntax": 1}},
		{"only metadata", []string{"CUSTOM.MIXED.schema"}, "", map[string]int{"schema": 1}},
		{"parent disabled", []string{"CUSTOM.MIXED"}, "CUSTOM.MIXED", map[string]int{}},
		{"one child disabled", []string{"CUSTOM.MIXED"}, "CUSTOM.MIXED.plan", map[string]int{"syntax": 1, "schema": 1}},
		{"explicit empty", []string{}, "", map[string]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := map[string]int{}
			registry := migrationMixedRegistry(t, calls)
			policy := DefaultRulePolicy()
			policy.DisabledRules[tc.disabled] = tc.disabled != ""
			registry = registry.WithPolicies(policy, analysis.DefaultDiagnosticPolicy())
			registry, err := registry.WithRuleSelection(tc.selected)
			if err != nil {
				t.Fatal(err)
			}
			ctx := notInCatalogContext(t, "SELECT id FROM accounts")
			p, err := registry.PrepareAnalysis(context.Background(), ctx)
			if err != nil {
				t.Fatal(err)
			}
			metadataLoads, explainLoads := 0, 0
			bound, relations := ctx.Bound, ctx.Relations
			ctx.Bound, ctx.Relations = nil, nil
			loadMetadata := func() { metadataLoads++; ctx.Bound, ctx.Relations = bound, relations }
			loadExplain := func() {
				explainLoads++
				ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", Relation: "accounts"}}
			}
			// The production dependency query drives these source callbacks. A
			// syntax-only completed selection never touches either online source.
			for _, requirement := range p.PendingRequirements() {
				if requirement == RequiresMetadata {
					loadMetadata()
				}
				if requirement == RequiresBoth || requirement == RequiresExplain {
					loadExplain()
				}
			}
			if _, err := p.Continue(ctx); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("completed/disabled/selection calls=%v want%v", calls, tc.want)
			}
			if metadataLoads != tc.want["schema"] || explainLoads != tc.want["plan"] {
				t.Fatalf("unused dependency loaded: metadata=%d explain=%d want=%v", metadataLoads, explainLoads, tc.want)
			}
			if len(p.PendingRequirements()) != 0 {
				t.Fatal("consumed preparation retains pending sources")
			}
		})
	}
}

func TestCheckedRegistryRejectsInvalidDefinitions(t *testing.T) {
	valid := RuleCheck{Name: "syntax", Requires: RequiresAST, Analyze: func(*AnalyzeContext) []*analysis.Issue { return nil }}
	for _, checks := range [][]RuleCheck{{{Name: "", Requires: RequiresAST, Analyze: valid.Analyze}}, {{Name: "x", Requires: "UNKNOWN", Analyze: valid.Analyze}}, {{Name: "x", Requires: RequiresAST}}, {valid, valid}} {
		registry := NewRegistry(migrationMixedRule{checks: checks, t: t})
		if registry.Validate() == nil {
			t.Fatal("invalid check accepted")
		}
		if _, err := registry.WithRuleSelection(nil); err == nil {
			t.Fatal("selection lost invalid definition error")
		}
		if registry.WithPolicies(DefaultRulePolicy(), analysis.DefaultDiagnosticPolicy()).Validate() == nil {
			t.Fatal("policy clone lost invalid definition")
		}
		ctx := notInCatalogContext(t, "SELECT id FROM accounts")
		if _, err := registry.PrepareAnalysis(context.Background(), ctx); err == nil {
			t.Fatal("invalid checks executed")
		}
	}
}
