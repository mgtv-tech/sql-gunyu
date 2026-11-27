package optimizer

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type preparationRule struct {
	name     string
	requires Requirement
	run      func(*AnalyzeContext) []*analysis.Issue
}

func (r preparationRule) Name() string                                { return r.name }
func (preparationRule) SubRules() []string                            { return nil }
func (r preparationRule) Requirements() Requirement                   { return r.requires }
func (r preparationRule) Analyze(c *AnalyzeContext) []*analysis.Issue { return r.run(c) }

func TestPreparedChecksRunOnceAndGainMetadata(t *testing.T) {
	statement, err := parser.Parse(`SELECT u.id FROM users u WHERE u.id = NULL AND u.id = 'bad'`)
	if err != nil {
		t.Fatal(err)
	}
	staticRuns, dynamicRuns := 0, 0
	registry := NewRegistry(
		preparationRule{"A.STATIC", RequiresAST, func(c *AnalyzeContext) []*analysis.Issue {
			staticRuns++
			if c.Relations != nil || c.Plan != nil {
				t.Fatal("static check saw online evidence")
			}
			return []*analysis.Issue{{Rule: "A.STATIC", Type: "NULL_COMPARISON", Severity: analysis.SeverityWarning, Column: "id"}}
		}},
		preparationRule{"B.CATALOG", RequiresMetadata, func(c *AnalyzeContext) []*analysis.Issue {
			dynamicRuns++
			if len(c.Relations) != 1 || c.Relations[0].OID != 7 {
				t.Fatal("metadata was not supplied")
			}
			return []*analysis.Issue{{Rule: "B.CATALOG", Type: "PREDICATE_TYPE_MISMATCH", Severity: analysis.SeverityWarning, Column: "id"}}
		}},
	)
	p, err := registry.PrepareAnalysis(context.Background(), &AnalyzeContext{Statement: statement, Language: "en"})
	if err != nil || len(p.StaticFacts()) != 1 || staticRuns != 1 || dynamicRuns != 0 {
		t.Fatalf("prepared=%+v error=%v counts=%d/%d", p, err, staticRuns, dynamicRuns)
	}
	before := *p.StaticFacts()[0]
	issues, err := p.Continue(&AnalyzeContext{Statement: statement, Relations: []*pgdb.Relation{{OID: 7}}})
	if err != nil || len(issues) != 2 || staticRuns != 1 || dynamicRuns != 1 {
		t.Fatalf("continued=%+v error=%v counts=%d/%d", issues, err, staticRuns, dynamicRuns)
	}
	if !reflect.DeepEqual(before, *p.StaticFacts()[0]) {
		t.Fatal("online continuation mutated completed static report")
	}
	if _, err := p.Continue(&AnalyzeContext{Statement: statement}); err == nil {
		t.Fatal("continuation consumed twice")
	}
}

func TestPreparedCancellationKeepsCompletedWork(t *testing.T) {
	statement, _ := parser.Parse("SELECT 1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	registry := NewRegistry(
		preparationRule{"A.FIRST", RequiresAST, func(*AnalyzeContext) []*analysis.Issue {
			cancel()
			return []*analysis.Issue{{Rule: "A.FIRST", Type: "COMPLETED", Severity: analysis.SeverityNotice}}
		}},
		preparationRule{"B.LATE", RequiresAST, func(*AnalyzeContext) []*analysis.Issue { t.Fatal("cancelled later check ran"); return nil }},
	)
	p, err := registry.PrepareAnalysis(ctx, &AnalyzeContext{Statement: statement})
	if !errors.Is(err, context.Canceled) || p == nil || len(p.StaticFacts()) != 1 || p.StaticFacts()[0].Type != "COMPLETED" {
		t.Fatalf("facts=%+v error=%v", p, err)
	}
	issues, err := p.Continue(&AnalyzeContext{Statement: statement})
	if !errors.Is(err, context.Canceled) || len(issues) != 1 {
		t.Fatalf("continuation lost completed facts=%+v error=%v", issues, err)
	}
}

func TestPreparedCatalogRulesAreNotLostAsCompletedAST(t *testing.T) {
	ctx := queryGroupingContext(t, `SELECT tenant_id, status, count(*) FROM events WHERE tenant_id = 7 GROUP BY tenant_id, status`)
	registry := NewDefaultRegistry()
	want := registry.Analyze(ctx)
	p, err := registry.PrepareAnalysis(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range p.StaticFacts() {
		if issue.Rule == "PG.REDUNDANT_GROUP_BY_EQUALITY" {
			t.Fatal("catalog finding produced during static preparation")
		}
	}
	got, err := p.Continue(ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("prepared/full registry mismatch: got=%+v want=%+v error=%v", got, want, err)
	}
	found := false
	for _, issue := range got {
		found = found || issue.Rule == "PG.REDUNDANT_GROUP_BY_EQUALITY"
	}
	if !found {
		t.Fatal("catalog grouping check was lost")
	}
}

func TestPreparedMixedNullAndTypeChecks(t *testing.T) {
	statement, err := parser.Parse(`SELECT id FROM events WHERE id = NULL AND id = '7'::text`)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 10, Schema: "public", Name: "events"}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry(nullComparisonRule{}, predicateTypeMismatchRule{})
	p, err := registry.PrepareAnalysis(context.Background(), &AnalyzeContext{Statement: statement})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.StaticFacts()) != 1 || p.StaticFacts()[0].Type != "NULL_COMPARISON" {
		t.Fatalf("static=%+v", p.StaticFacts())
	}
	evidence := &AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{{OID: 10, Schema: "public", Name: "events", Columns: []pgdb.Column{{AttributeNumber: 1, Name: "id", TypeOID: 23}}}}}
	got, err := p.Continue(evidence)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, issue := range got {
		counts[issue.Type]++
	}
	if !reflect.DeepEqual(counts, map[string]int{"NULL_COMPARISON": 1, "PREDICATE_TYPE_MISMATCH": 1}) {
		t.Fatalf("mixed checks=%v", counts)
	}
	if !reflect.DeepEqual(got, registry.Analyze(evidence)) {
		t.Fatal("staged/full facts differ")
	}
}
