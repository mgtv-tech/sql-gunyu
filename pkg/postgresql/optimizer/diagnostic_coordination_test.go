package optimizer

import (
	"encoding/json"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func TestDiagnosticCoordinationPlanOccurrencesStaySeparate(t *testing.T) {
	plan := &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Nested Loop", Children: []*explain.PlanNode{
		{Path: "0.0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "a", PlanRows: 20000},
		{Path: "0.1", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "b", PlanRows: 20000},
	}}}
	issues := NewRegistry(sequentialScanRule{minimumRows: 1000}).Analyze(&AnalyzeContext{Plan: plan})
	if len(issues) != 2 {
		t.Fatalf("self-join scans collapsed: %d", len(issues))
	}
	got := map[string]string{}
	for _, issue := range issues {
		if len(issue.Targets) != 1 {
			t.Fatal("native occurrence target missing")
		}
		got[issue.Targets[0].Alias] = issue.Targets[0].PlanPath
	}
	if !reflect.DeepEqual(got, map[string]string{"a": "0.0", "b": "0.1"}) {
		t.Fatalf("native scope=%v", got)
	}
}

func TestDiagnosticCoordinationBlockedExpressionAbsorbsOwnScan(t *testing.T) {
	ctx := whereIndexContext(t, `SELECT id FROM events WHERE abs(id)=7`, catalogTestIndex("btree", "id"))
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(abs(id) = 7)"}}}}
	before, _ := json.Marshal(ctx)
	issues := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
	if len(issues) != 1 || issues[0].Rule != "PG.PREDICATE_EXPRESSION" {
		t.Fatalf("one explained cause should retain scan evidence: %+v", issues)
	}
	issue := issues[0]
	if issue.Source != analysis.IssueSourceCombined || len(issue.Targets) != 1 || issue.Targets[0].PlanPath != "0" || issue.Targets[0].Alias != "events" {
		t.Fatalf("lost causal/plan scope: %+v", issue)
	}
	if issue.DescriptionRef == nil || issue.DescriptionRef.Args["Rows"] != int64(20000) {
		t.Fatalf("native estimated rows lost: %+v", issue.DescriptionRef)
	}
	after, _ := json.Marshal(ctx)
	if string(before) != string(after) {
		t.Fatal("coordinator changed AST/catalog/native plan")
	}
}

func TestDiagnosticCoordinationConservativeEvidenceBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, sql   string
		mutate      func(*AnalyzeContext)
		observed    int
		absorbsScan bool
	}{
		{name: "served second conjunct", sql: `SELECT id FROM events WHERE abs(id)=7 AND id=7`},
		// Parser-owned branches now prove these two formerly unsupported cases.
		{name: "other second conjunct", sql: `SELECT id FROM events WHERE abs(id)=7 AND label='x'`, observed: 1, absorbsScan: true},
		{name: "OR branches", sql: `SELECT id FROM events WHERE abs(id)=7 OR abs(id)=8`, observed: 1},
		{name: "logical NOT", sql: `SELECT id FROM events WHERE NOT(abs(id)=7)`},
		{name: "CASE", sql: `SELECT id FROM events WHERE CASE WHEN id>0 THEN abs(id) ELSE id END=7`},
		{name: "nested correlation", sql: `SELECT id FROM events WHERE EXISTS(SELECT 1 FROM events e WHERE abs(e.id)=events.id)`},
		{name: "no catalog", mutate: func(c *AnalyzeContext) { c.Relations = nil }},
		{name: "no binding", mutate: func(c *AnalyzeContext) { c.Bound = nil }},
		{name: "OID conflict", mutate: func(c *AnalyzeContext) { c.Bound.Relations[0].OID = 99 }},
		{name: "no index", mutate: func(c *AnalyzeContext) { c.Relations[0].Indexes = nil }},
		{name: "nonleading key", mutate: func(c *AnalyzeContext) {
			c.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "label", "id")}
		}},
		{name: "other indexed column", mutate: func(c *AnalyzeContext) { c.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "label")} }},
		{name: "hash index", mutate: func(c *AnalyzeContext) { c.Relations[0].Indexes[0].AccessMethod = "hash" }},
		{name: "not ready", mutate: func(c *AnalyzeContext) { c.Relations[0].Indexes[0].Ready = false }},
		{name: "invalid index", mutate: func(c *AnalyzeContext) { c.Relations[0].Indexes[0].Valid = false }},
		{name: "not live", mutate: func(c *AnalyzeContext) { c.Relations[0].Indexes[0].Live = false }},
		{name: "unknown operator class", mutate: func(c *AnalyzeContext) { c.Relations[0].Indexes[0].OperatorClasses = []string{"custom_ops"} }},
		{name: "partial alternative", mutate: func(c *AnalyzeContext) {
			idx := catalogTestIndex("btree", "id")
			idx.Predicate = "id>0"
			c.Relations[0].Indexes = append(c.Relations[0].Indexes, idx)
		}},
		{name: "expression alternative", mutate: func(c *AnalyzeContext) {
			idx := catalogTestIndex("btree", "")
			idx.Expression = "abs(id)"
			c.Relations[0].Indexes = append(c.Relations[0].Indexes, idx)
		}},
		{name: "native filter conflict", mutate: func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "(lower(label) = 'x')" }},
		{name: "native filter absent", mutate: func(c *AnalyzeContext) { c.Plan.Root.Conditions = nil }},
		{name: "native alias conflict", mutate: func(c *AnalyzeContext) { c.Plan.Root.Alias = "another" }},
		{name: "native namespace conflict", mutate: func(c *AnalyzeContext) { c.Plan.Root.Schema = "archive" }},
		{name: "native OID conflict", mutate: func(c *AnalyzeContext) { c.Plan.Root.RelationOID = 99 }},
		{name: "missing native path", mutate: func(c *AnalyzeContext) { c.Plan.Root.Path = "" }},
		{name: "unobserved AST", mutate: func(c *AnalyzeContext) { c.Statement.NativeNodeTypes = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := tc.sql
			if sql == "" {
				sql = `SELECT id FROM events WHERE abs(id)=7`
			}
			ctx := whereIndexContext(t, sql, catalogTestIndex("btree", "id"))
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(abs(id) = 7)"}}}}
			if tc.mutate != nil {
				tc.mutate(ctx)
			}
			registry := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000})
			got := registry.Analyze(ctx)
			if rules(got)["PG.SEQUENTIAL_SCAN"] != 1-boolCount(tc.absorbsScan) {
				t.Fatalf("unproven cause suppressed independent scan: %+v", got)
			}
			observed := 0
			for _, issue := range got {
				if issue.DescriptionRef != nil && issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
					observed++
				}
			}
			if observed != tc.observed {
				t.Fatalf("observed predicates=%d, want %d: %+v", observed, tc.observed, got)
			}
		})
	}
}

func TestDiagnosticCoordinationRuleSelectionLanguageAndOverrides(t *testing.T) {
	ctx := whereIndexContext(t, `SELECT id FROM events WHERE abs(id)=7`, catalogTestIndex("btree", "id"))
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(abs(id) = 7)"}}}}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	ctx.Catalog = catalog
	for _, name := range []string{"PG.PREDICATE_EXPRESSION", "PG.SEQUENTIAL_SCAN"} {
		policy := DefaultRulePolicy()
		policy.DisabledRules[name] = true
		issues := newRegistry(policy, analysis.DefaultDiagnosticPolicy(), predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
		if len(issues) != 1 || issues[0].Rule == name || issues[0].DescriptionRef.ID == predicateObservedScanMessage.ID {
			t.Fatalf("disabled rule invented causal evidence: %+v", issues)
		}
	}
	registry := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000})
	english := registry.Analyze(ctx)
	ctx.Language = "zh-CN"
	chinese := registry.Analyze(ctx)
	if english[0].Description.Text == chinese[0].Description.Text || !strings.Contains(chinese[0].Description.Text, "估算输出 20000 行") {
		t.Fatalf("localized coordinated evidence: %+v", chinese)
	}
	policy := DefaultRulePolicy()
	policy.PriorityOverrides["PREDICATE_EXPRESSION"] = 9
	diagnostic := analysis.DefaultDiagnosticPolicy()
	diagnostic.Severity.Overrides = map[string]analysis.Severity{"PREDICATE_EXPRESSION": analysis.SeverityInfo}
	got := newRegistry(policy, diagnostic, predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
	if len(got) != 1 || got[0].Severity != analysis.SeverityInfo || got[0].Suggestions[0].Priority != 9 {
		t.Fatalf("post-coordination overrides lost: %+v", got)
	}
	for _, suggestion := range got[0].Suggestions {
		if suggestion.Action != nil {
			t.Fatal("unproven executable rewrite")
		}
	}
}

func TestDiagnosticCoordinationConcurrentAndDeterministic(t *testing.T) {
	ctx := whereIndexContext(t, `SELECT id FROM events WHERE abs(id)=7`, catalogTestIndex("btree", "id"))
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(abs(id) = 7)"}}}}
	left := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000})
	right := NewRegistry(sequentialScanRule{minimumRows: 1000}, predicateExpressionRule{})
	want := left.Analyze(ctx)
	before, _ := json.Marshal(ctx)
	var wg sync.WaitGroup
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if got := right.Analyze(ctx); !reflect.DeepEqual(got, want) {
					t.Error("unstable coordinated result")
				}
			}
		}()
	}
	wg.Wait()
	after, _ := json.Marshal(ctx)
	if string(before) != string(after) {
		t.Fatal("shared evidence mutated")
	}
}

func BenchmarkDiagnosticCoordination(b *testing.B) {
	ctx := whereIndexContext(b, `SELECT id FROM events WHERE abs(id)=7`, catalogTestIndex("btree", "id"))
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(abs(id) = 7)"}}}}
	registry := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		registry.Analyze(ctx)
	}
}

func TestDiagnosticCoordinationDuplicateEvidenceAndAdvice(t *testing.T) {
	makeIssue := func(severity analysis.Severity, id, sql string) *analysis.Issue {
		return &analysis.Issue{Rule: "PG.TEST", Type: "TEST", Source: analysis.IssueSourceExplain, Severity: severity, Schema: "public", Table: "events", Targets: []analysis.SQLTarget{{Alias: "e", PlanPath: "0"}}, Evidence: []analysis.EvidenceRef{{Kind: "FINDING", ObjectID: id}}, Suggestions: []*analysis.Suggestion{{ID: id, Type: analysis.SuggestionIndex, Summary: id, Action: &analysis.Action{Type: analysis.ActionSQL, SQL: sql}}}}
	}
	a, b := makeIssue(analysis.SeverityWarning, "a", "CREATE INDEX idx_a ON events(id)"), makeIssue(analysis.SeverityError, "b", "CREATE INDEX idx_b ON events(label)")
	before, _ := json.Marshal([]*analysis.Issue{a, b})
	first := finalizeIssues([]*analysis.Issue{a, b}, DefaultRulePolicy(), analysis.SeverityPolicy{})
	second := finalizeIssues([]*analysis.Issue{b, a}, DefaultRulePolicy(), analysis.SeverityPolicy{})
	if !reflect.DeepEqual(first, second) || len(first) != 1 || len(first[0].Suggestions) != 2 || len(first[0].Evidence) != 2 || first[0].Severity != analysis.SeverityError {
		t.Fatalf("unstable/lossy merge: %+v / %+v", first, second)
	}
	after, _ := json.Marshal([]*analysis.Issue{a, b})
	if string(before) != string(after) {
		t.Fatal("dedup mutated input issues")
	}
	// Distinct DDL survives even when the producer reuses its suggestion identity.
	b.Suggestions[0].ID = "a"
	b.Suggestions[0].Summary = "a"
	first = finalizeIssues([]*analysis.Issue{a, b}, DefaultRulePolicy(), analysis.SeverityPolicy{})
	second = finalizeIssues([]*analysis.Issue{b, a}, DefaultRulePolicy(), analysis.SeverityPolicy{})
	if !reflect.DeepEqual(first, second) || len(first) != 1 || len(first[0].Suggestions) != 2 {
		t.Fatalf("distinct DDL was lost or ordered inconsistently: %+v / %+v", first, second)
	}
	actions := map[string]bool{}
	for _, suggestion := range first[0].Suggestions {
		actions[suggestion.Action.SQL] = true
	}
	if !actions["CREATE INDEX idx_a ON events(id)"] || !actions["CREATE INDEX idx_b ON events(label)"] {
		t.Fatalf("merged actions = %v", actions)
	}
}

func TestDiagnosticCoordinationIndependentPlanSymptoms(t *testing.T) {
	for _, tc := range []struct {
		name string
		rule Rule
		node func(string) *explain.PlanNode
	}{
		{"sort", explicitSortRule{minimumRows: 1000}, func(path string) *explain.PlanNode {
			return &explain.PlanNode{Path: path, NodeType: "Sort", PlanRows: 10000}
		}},
		{"nested loop", highNestedLoopRule{minimumRows: 1000}, func(path string) *explain.PlanNode {
			return &explain.PlanNode{Path: path, NodeType: "Nested Loop", PlanRows: 10000}
		}},
		{"aggregate", largeAggregationRule{minimumInputRows: 1000}, func(path string) *explain.PlanNode {
			return &explain.PlanNode{Path: path, NodeType: "Aggregate", PlanRows: 10, Children: []*explain.PlanNode{{Path: path + ".0", NodeType: "Index Scan", PlanRows: 10000}}}
		}},
		{"materialize", largeMaterializationRule{minimumRows: 1000}, func(path string) *explain.PlanNode {
			return &explain.PlanNode{Path: path, NodeType: "Materialize", PlanRows: 10000}
		}},
		{"subplan", highCostSubplanRule{minimumCost: 1000}, func(path string) *explain.PlanNode {
			return &explain.PlanNode{Path: path, NodeType: "Result", ParentRelationship: "SubPlan", PlanRows: 10, TotalCost: 2000}
		}},
		{"CTE consumer", largeCTEScanRule{minimumRows: 1000}, func(path string) *explain.PlanNode {
			return &explain.PlanNode{Path: path, NodeType: "CTE Scan", PlanRows: 10000, Alias: "shared_cte"}
		}},
		{"window sort", largeWindowSortRule{minimumInputRows: 1000}, func(path string) *explain.PlanNode {
			return &explain.PlanNode{Path: path, NodeType: "WindowAgg", PlanRows: 10000, Children: []*explain.PlanNode{{Path: path + ".0", NodeType: "Sort", PlanRows: 10000}}}
		}},
		{"hash build", hashJoinBuildSideLargeRule{minimumRows: 1000, minimumBytes: 1000000}, func(path string) *explain.PlanNode {
			return &explain.PlanNode{Path: path, NodeType: "Hash Join", PlanRows: 10000, Children: []*explain.PlanNode{{Path: path + ".0", NodeType: "Hash", PlanRows: 10000}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Append", Children: []*explain.PlanNode{tc.node("0.0"), tc.node("0.1")}}}
			issues := NewRegistry(tc.rule).Analyze(&AnalyzeContext{Plan: plan})
			if len(issues) != 2 {
				t.Fatalf("independent %s nodes collapsed: %d", tc.name, len(issues))
			}
			scopes := map[string]bool{}
			for _, issue := range issues {
				if len(issue.Targets) != 1 || issue.Targets[0].PlanPath == "" {
					t.Fatal("native node scope missing")
				}
				scopes[issue.Targets[0].PlanPath] = true
			}
			if len(scopes) != 2 {
				t.Fatalf("different nodes share identity: %v", scopes)
			}
		})
	}
}
