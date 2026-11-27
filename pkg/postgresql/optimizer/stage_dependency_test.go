package optimizer

import (
	"context"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestPreparedDependencyAndDisableMatrix(t *testing.T) {
	for _, disabled := range []string{"", "A.STATIC", "B.CATALOG", "C.PLAN"} {
		t.Run(disabled, func(t *testing.T) {
			calls := map[string]int{}
			makeRule := func(name string, requirement Requirement) Rule {
				return preparationRule{name, requirement, func(*AnalyzeContext) []*analysis.Issue {
					calls[name]++
					return []*analysis.Issue{{Rule: name, Type: name, Severity: analysis.SeverityNotice}}
				}}
			}
			policy := DefaultRulePolicy()
			policy.DisabledRules[disabled] = disabled != ""
			registry := newRegistry(policy, analysis.DefaultDiagnosticPolicy(), makeRule("A.STATIC", RequiresAST), makeRule("B.CATALOG", RequiresMetadata), makeRule("C.PLAN", RequiresBoth))
			ctx := notInCatalogContext(t, "SELECT id FROM accounts")
			p, err := registry.PrepareAnalysis(context.Background(), ctx)
			if err != nil {
				t.Fatal(err)
			}
			if calls["A.STATIC"] != boolCount(disabled != "A.STATIC") || calls["B.CATALOG"] != 0 || calls["C.PLAN"] != 0 {
				t.Fatalf("early stages=%v", calls)
			}
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", Relation: "accounts"}}
			issues, err := p.Continue(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"A.STATIC", "B.CATALOG", "C.PLAN"} {
				if calls[name] != boolCount(disabled != name) {
					t.Fatalf("completed/disabled rerun: %v", calls)
				}
			}
			if len(issues) != 3-boolCount(disabled != "") {
				t.Fatalf("result stages=%#v", issues)
			}
			if _, err := p.Continue(ctx); err == nil {
				t.Fatal("second continuation permitted")
			}
		})
	}
}

func TestCatalogDependencyFamilies(t *testing.T) {
	want := map[string]Requirement{
		"PG.NULL_COMPARISON": RequiresAST, "PG.WHERE_COLUMN_WITHOUT_INDEX": RequiresMetadata,
		"PG.PREDICATE_TYPE_MISMATCH": RequiresMetadata, "PG.COMPOSITE_INDEX_LEADING_COLUMN": RequiresMetadata,
		"PG.JOIN_INDEX_COVERAGE": RequiresMetadata, "PG.JOIN_COLUMN_TYPE_MISMATCH": RequiresMetadata,
		"PG.COLLATION_MISMATCH": RequiresMetadata, "PG.IDENTITY_COLUMN_EXPLICIT_VALUE": RequiresMetadata,
		"PG.ORDER_BY_WIDE_VALUE": RequiresBoth,
	}
	for _, descriptor := range DefaultRuleCatalog() {
		if requirement, exists := want[descriptor.Name]; exists {
			if descriptor.Requires != requirement {
				t.Fatalf("%s requires %s want %s", descriptor.Name, descriptor.Requires, requirement)
			}
			delete(want, descriptor.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing dependency descriptors=%v", want)
	}
	// PostgreSQL splits the source's metadata-only expression check into a
	// syntax finding plus optional immutable enrichment, preserving offline facts.
	var rule Rule = predicateExpressionRule{}
	if rule.Requirements() != RequiresAST {
		t.Fatal("source-only expression check lost")
	}
	if _, ok := rule.(StaticEnricher); !ok {
		t.Fatal("catalog enrichment dependency lost")
	}
	ctx := whereIndexContext(t, "SELECT id FROM events WHERE abs(id)=1", catalogTestIndex("btree", "id"))
	p, err := NewRegistry(rule).PrepareAnalysis(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.StaticFacts()) != 1 || p.StaticFacts()[0].Source != analysis.IssueSourceAST {
		t.Fatal("offline finding borrowed metadata")
	}
	got, err := p.Continue(ctx)
	if err != nil || len(got) != 1 || got[0].Source != analysis.IssueSourceCombined {
		t.Fatalf("metadata enrichment=%#v %v", got, err)
	}
	if !reflect.DeepEqual(got, NewRegistry(rule).Analyze(ctx)) {
		t.Fatal("staged metadata fact differs")
	}
	var empty parser.Statement
	if _, err := NewRegistry(rule).PrepareAnalysis(context.Background(), &AnalyzeContext{Statement: &empty}); err != nil {
		t.Fatal(err)
	}
}

func TestRuleTagSourceFamilies(t *testing.T) {
	want := map[string][]string{
		"PG.SELECT_WITHOUT_FILTER":     {"dynamic", "plan", "safety"},
		"PG.OR_DIFFERENT_RELATIONS":    {"index", "join", "static"},
		"PG.JOIN_COLUMN_WITHOUT_INDEX": {"dynamic", "index", "join", "plan"},
		"PG.JOIN_INDEX_COVERAGE":       {"dynamic", "index", "join", "plan"},
		"PG.FORBIDDEN_FUNCTION":        {"safety", "static", "style"},
	}
	for _, d := range DefaultRuleCatalog() {
		if tags, ok := want[d.Name]; ok {
			if !reflect.DeepEqual(d.Tags, tags) {
				t.Fatalf("%s tags=%v want%v", d.Name, d.Tags, tags)
			}
			delete(want, d.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing source tag families=%v", want)
	}
}
