package optimizer

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func predicateSelfJoinContext(t *testing.T, sql string) *AnalyzeContext {
	t.Helper()
	ctx := migrationDynamicContext(t, sql)
	idx := catalogTestIndex("btree", "age")
	idx.Name = "idx_users_age"
	ctx.Relations[0].Indexes = []pgdb.Index{idx}
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Hash Join", JoinType: "Inner", Conditions: []explain.Condition{{Kind: "Hash Cond", Expression: "(abs(a.age) = abs(b.age))"}}, Children: []*explain.PlanNode{
		{Path: "0/0", NodeType: "Seq Scan", Schema: "public", Relation: "users", Alias: "a", PlanRows: 20000},
		{Path: "0/1", NodeType: "Seq Scan", Schema: "public", Relation: "users", Alias: "b", PlanRows: 20000},
	}}}
	return ctx
}

func TestPredicateSelfJoinOperandIdentity(t *testing.T) {
	ctx := predicateSelfJoinContext(t, `SELECT a.id FROM users a JOIN users b ON abs(a.age)=abs(b.age)`)
	issues := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
	if len(issues) != 2 {
		t.Fatalf("want two distinct blocked operands, got %#v", issues)
	}
	aliases := map[string]bool{}
	for _, issue := range issues {
		if issue.Rule != "PG.PREDICATE_EXPRESSION" || issue.Source != analysis.IssueSourceCombined || issue.DescriptionRef.ID != predicateObservedScanMessage.ID || len(issue.Targets) != 1 {
			t.Fatalf("missing coordinated operand: %+v", issue)
		}
		aliases[issue.Targets[0].Alias] = true
	}
	if !aliases["a"] || !aliases["b"] {
		t.Fatalf("operand aliases collapsed: %v", aliases)
	}
}

func TestPredicateJoinRejectsUnprovenOtherOperand(t *testing.T) {
	ctx := predicateSelfJoinContext(t, `SELECT a.id FROM users a JOIN users b ON abs(a.age)=b.age WHERE EXISTS (SELECT 1 FROM orders b WHERE b.age=1)`)
	ctx.Plan.Root.Conditions[0].Expression = "(abs(a.age) = b.age)"
	// The only b scan in this join is a different physical relation. Matching
	// the text and a's identity alone cannot establish the ON leaf's origin.
	ctx.Plan.Root.Children[1].Relation = "orders"
	issues := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
	for _, issue := range issues {
		if issue.DescriptionRef != nil && issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
			t.Fatalf("wrong operand upgraded: %+v", issue)
		}
	}
	if rules(issues)["PG.SEQUENTIAL_SCAN"] != 2 {
		t.Fatalf("lost independent scans: %v", rules(issues))
	}
}

func predicateTargetsAreSyntaxOnly(issue *analysis.Issue) bool {
	if issue.Rule != "PG.PREDICATE_EXPRESSION" {
		return len(issue.Targets) == 0
	}
	if len(issue.Targets) != 1 {
		return false
	}
	target := issue.Targets[0]
	return target.BindingStatus == analysis.BindingUnresolved && target.TableID == "" && target.ReferenceID == "" && target.PlanPath == "" && target.QueryBlockID != "" && target.Clause == issue.Clause && target.Location != nil && len(target.Columns) == 1 && target.Columns[0] == issue.Column
}

func TestPredicateAttributionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, sql, kind, condition string
		explained, scans           int
	}{
		{"one blocked alias", `SELECT a.id FROM users a JOIN users b ON abs(b.age)=a.age`, "Inner", `(abs(b.age) = a.age)`, 1, 1},
		{"left preserved", `SELECT a.id FROM users a LEFT JOIN users b ON abs(a.age)=b.age`, "Left", `(abs(a.age) = b.age)`, 0, 2},
		{"left inner", `SELECT a.id FROM users a LEFT JOIN users b ON abs(b.age)=a.age`, "Left", `(abs(b.age) = a.age)`, 1, 1},
		{"full retained", `SELECT a.id FROM users a FULL JOIN users b ON abs(b.age)=a.age`, "Full", `(abs(b.age) = a.age)`, 0, 2},
		{"OR independent scan", `SELECT a.id FROM users a JOIN users b ON abs(b.age)=a.age OR b.name=a.name`, "Inner", `((abs(b.age) = a.age) OR (b.name = a.name))`, 1, 2},
		{"same key residual", `SELECT a.id FROM users a JOIN users b ON abs(b.age)=a.age AND b.age=a.age`, "Inner", `((abs(b.age) = a.age) AND (b.age = a.age))`, 0, 2},
		{"unqualified ambiguous", `SELECT a.id FROM users a JOIN users b ON abs(age)=a.age`, "Inner", `(abs(age) = a.age)`, 0, 2},
		{"shadowed alias", `SELECT a.id FROM users a JOIN users b ON abs(b.age)=a.age WHERE EXISTS (SELECT 1 FROM users b WHERE abs(b.age)=1)`, "Inner", `(abs(b.age) = a.age)`, 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := predicateSelfJoinContext(t, tc.sql)
			ctx.Plan.Root.JoinType = tc.kind
			ctx.Plan.Root.Conditions[0].Expression = tc.condition
			registry := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000})
			original, _ := json.Marshal(ctx)
			issues := registry.Analyze(ctx)
			explained := 0
			for _, issue := range issues {
				if issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
					explained++
					target := issue.Targets[0]
					if issue.DescriptionRef.Args["Index"] != "idx_users_age" || len(target.PredicateSources) != 1 || target.QueryBlockID != "qb:0" || target.PlanPath == "" {
						t.Fatalf("lost provenance: %+v", issue)
					}
					if tc.name == "OR independent scan" && issue.Severity != analysis.SeverityWarning {
						t.Fatal("partial branch escalated whole scan")
					}
				}
			}
			if explained != tc.explained || rules(issues)["PG.SEQUENTIAL_SCAN"] != tc.scans {
				t.Fatalf("explained=%d rules=%v", explained, rules(issues))
			}
			prepared, err := registry.PrepareAnalysis(context.Background(), ctx)
			if err != nil {
				t.Fatal(err)
			}
			continued, err := prepared.Continue(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(issues, continued) {
				t.Fatal("staged analysis changed ownership")
			}
			reversed := NewRegistry(sequentialScanRule{minimumRows: 1000}, predicateExpressionRule{}).Analyze(ctx)
			if !reflect.DeepEqual(issues, reversed) {
				left, _ := json.Marshal(issues)
				right, _ := json.Marshal(reversed)
				t.Fatalf("rule ordering or duplicate source changed diagnostics\n%s\n%s", left, right)
			}
			raw := predicateExpressionRule{}.Analyze(ctx)
			raw = append(raw, predicateExpressionRule{}.Analyze(ctx)...)
			raw = append(raw, (sequentialScanRule{minimumRows: 1000}).Analyze(ctx)...)
			merged := finalizeIssues(coordinateDiagnosticIssues(ctx, raw), DefaultRulePolicy(), analysis.SeverityPolicy{})
			if !reflect.DeepEqual(rules(issues), rules(merged)) {
				t.Fatal("duplicate producer changed diagnostic counts")
			}
			after, _ := json.Marshal(ctx)
			if string(original) != string(after) {
				t.Fatal("mutated input")
			}
		})
	}
}

func TestPredicateBranchSourcesAndClone(t *testing.T) {
	ctx := predicateSelfJoinContext(t, `SELECT a.id FROM users a JOIN users b ON a.id=b.id WHERE abs(b.age)=1 AND (b.name='a' OR b.name='b')`)
	facts := predicateExpressionRule{}.Analyze(ctx)
	if len(facts) != 1 || len(facts[0].Targets[0].PredicateSources) != 2 {
		t.Fatalf("sources=%+v", facts)
	}
	for i, source := range facts[0].Targets[0].PredicateSources {
		if source.QueryBlockID != "qb:0" || source.Clause != "WHERE" || source.BranchOrdinal != i || ctx.Statement.SQL[source.Location.StartOffset:source.Location.EndOffset] != "b.age" {
			t.Fatalf("branch %d=%+v", i, source)
		}
	}
	report := (&analysis.AnalyzeResult{Issues: facts}).Clone()
	report.Issues[0].Targets[0].PredicateSources[0].BranchOrdinal = 99
	if facts[0].Targets[0].PredicateSources[0].BranchOrdinal != 0 {
		t.Fatal("clone mutated source")
	}
	wire, err := json.Marshal(&analysis.AnalyzeResult{Issues: facts})
	if err != nil {
		t.Fatal(err)
	}
	var restored analysis.AnalyzeResult
	if err := json.Unmarshal(wire, &restored); err != nil {
		t.Fatal(err)
	}
	zh := RenderResult(&restored, ctx.Catalog, "zh-CN")
	if zh.Issues[0].Description.Text == facts[0].Description.Text || !reflect.DeepEqual(zh.Issues[0].Targets, facts[0].Targets) {
		t.Fatal("localization changed source or failed")
	}
}

func TestIndexCandidatePredicateBranchSources(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT a.age FROM users a WHERE a.age=1 OR a.age=2 OR a.age=3`)
	groups := GenerateStatementIndexAlternatives(ctx.Statement, ctx.Bound, ctx.Relations)
	if len(groups) != 1 || len(groups[0].Candidates) != 1 {
		t.Fatalf("designs=%+v", groups)
	}
	candidate := groups[0].Candidates[0]
	sources := candidate.SourceOccurrences()
	if len(sources) != 1 || len(sources[0].PredicateSources) != 3 {
		t.Fatalf("sources=%+v", sources)
	}
	for i, source := range sources[0].PredicateSources {
		if source.BranchOrdinal != i || source.Clause != "WHERE" || ctx.Statement.SQL[source.Location.StartOffset:source.Location.EndOffset] != "a.age" {
			t.Fatalf("source=%+v", source)
		}
	}

	// Literal values and branch order affect source positions, never design identity.
	changed := migrationDynamicContext(t, `SELECT a.age FROM users a WHERE a.age=300 OR a.age=200 OR a.age=100`)
	variants := GenerateStatementIndexAlternatives(changed.Statement, changed.Bound, changed.Relations)
	if len(variants) != 1 || len(variants[0].Candidates) != 1 || variants[0].Candidates[0].Suggestion.ID != candidate.Suggestion.ID || variants[0].Candidates[0].Suggestion.Action.SQL != candidate.Suggestion.Action.SQL {
		t.Fatal("predicate values changed persistent design")
	}
	sources[0].PredicateSources[0].BranchOrdinal = 99
	if candidate.SourceOccurrences()[0].PredicateSources[0].BranchOrdinal != 0 {
		t.Fatal("source getter aliases producer")
	}
}

func TestPredicatePlannerAliasCollisionStaysUnbound(t *testing.T) {
	ctx := predicateSelfJoinContext(t, `SELECT a.id FROM users a JOIN users b_1 ON abs(b_1.age)=a.age`)
	ctx.Plan.Root.Children[1].Alias = "b_1"
	ctx.Plan.Root.Conditions[0].Expression = "(abs(b_1.age) = a.age)"
	issues := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
	if rules(issues)["PG.SEQUENTIAL_SCAN"] != 2 {
		t.Fatalf("planner-generated alias collision claimed SQL ownership: %v", rules(issues))
	}
	for _, issue := range issues {
		if issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
			t.Fatal("uncertain alias promoted")
		}
	}
}

func BenchmarkPredicateAttribution(b *testing.B) {
	for _, count := range []int{8, 64} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			var queries []string
			root := &explain.PlanNode{Path: "0", NodeType: "Append"}
			for i := 0; i < count; i++ {
				alias := "u" + strconv.Itoa(i)
				queries = append(queries, "SELECT "+alias+".id FROM users "+alias+" WHERE abs("+alias+".age)=1")
				root.Children = append(root.Children, &explain.PlanNode{Path: "0/" + strconv.Itoa(i), NodeType: "Seq Scan", Schema: "public", Relation: "users", Alias: alias, PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(abs(age) = 1)"}}})
			}
			statement, err := parser.Parse(strings.Join(queries, " UNION ALL "))
			if err != nil {
				b.Fatal(err)
			}
			bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 1, Schema: "public", Name: "users"}}, []string{"public"})
			if err != nil {
				b.Fatal(err)
			}
			relation := testRelation(1, "users", "id", "age")
			relation.Indexes = []pgdb.Index{catalogTestIndex("btree", "age")}
			ctx := &AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{relation}, Plan: &explain.NativePlan{Root: root}}
			registry := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000})
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if got := registry.Analyze(ctx); len(got) != count {
					b.Fatalf("diagnostic count=%d", len(got))
				}
			}
		})
	}
}
