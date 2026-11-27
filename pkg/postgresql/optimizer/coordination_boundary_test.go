package optimizer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestOrderingCoordination(t *testing.T) {
	for _, tc := range []struct {
		name, sql    string
		group, order int
		disabled     bool
	}{
		{"function and arithmetic", `SELECT abs(id),count(*) FROM events GROUP BY abs(id) ORDER BY abs(id)+1`, 1, 1, false},
		{"plain columns", `SELECT id,count(*) FROM events GROUP BY id ORDER BY id`, 0, 0, false},
		{"constant and ordinal", `SELECT id FROM events GROUP BY 1,id ORDER BY 'x'`, 0, 0, false},
		{"style is not expression evidence", `SELECT a,b,c,d,e FROM events GROUP BY a,b,c,d,e ORDER BY a,b,c,d,e`, 0, 0, false},
		{"disabled expressions", `SELECT abs(id) FROM events GROUP BY abs(id) ORDER BY abs(id)`, 0, 0, true},
		{"nested expression belongs to inner block", `SELECT d.id FROM (SELECT id FROM events ORDER BY abs(id)) d ORDER BY d.id`, 0, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			ctx := &AnalyzeContext{Statement: statement, Plan: &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Append", Children: []*explain.PlanNode{
				{Path: "0.0", NodeType: "Sort", PlanRows: 20000},
				{Path: "0.1", NodeType: "Sort", PlanRows: 30000},
				{Path: "0.2", NodeType: "Materialize", PlanRows: 40000},
			}}}}
			policy := DefaultRulePolicy()
			if tc.disabled {
				policy.DisabledRules["PG.GROUP_BY_EXPRESSION"] = true
				policy.DisabledRules["PG.ORDER_BY_EXPRESSION"] = true
			}
			registry := newRegistry(policy, analysis.DefaultDiagnosticPolicy(), groupByExpressionRule{}, orderByExpressionRule{}, explicitSortRule{minimumRows: 1000}, largeMaterializationRule{minimumRows: 1000})
			catalog, err := locale.NewCatalog()
			if err != nil {
				t.Fatal(err)
			}
			ctx.Catalog = catalog
			var englishIDs []string
			for _, language := range []string{"en", "zh-CN", "fr"} {
				ctx.Language = language
				issues := registry.Analyze(ctx)
				got := rules(issues)
				if got["PG.GROUP_BY_EXPRESSION"] != tc.group || got["PG.ORDER_BY_EXPRESSION"] != tc.order || got["PG.EXPLICIT_SORT"] != 2 || got["PG.LARGE_MATERIALIZATION"] != 1 {
					t.Fatalf("independent expression/native symptoms=%v", got)
				}
				var refs []string
				for _, issue := range issues {
					if issue.DescriptionRef == nil {
						t.Fatal("lost translatable message reference")
					}
					refs = append(refs, issue.DescriptionRef.ID)
					if issue.Rule == "PG.GROUP_BY_EXPRESSION" || issue.Rule == "PG.ORDER_BY_EXPRESSION" {
						if issue.Source != analysis.IssueSourceAST || len(issue.Targets) != 0 || issue.Location == nil {
							t.Fatalf("expression absorbed unrelated plan evidence: %+v", issue)
						}
						if issue.Rule == "PG.GROUP_BY_EXPRESSION" && issue.Clause != "GROUP_BY" || issue.Rule == "PG.ORDER_BY_EXPRESSION" && issue.Clause != "ORDER_BY" {
							t.Fatal("clause ownership lost")
						}
					} else if len(issue.Targets) != 1 || issue.Targets[0].PlanPath == "" || issue.Source != analysis.IssueSourceExplain {
						t.Fatalf("native occurrence lost: %+v", issue)
					}
				}
				if language == "en" {
					englishIDs = refs
				} else if !reflect.DeepEqual(refs, englishIDs) {
					t.Fatal("language changed stable message refs")
				}
			}
			ctx.Plan = nil
			if got := rules(registry.Analyze(ctx)); got["PG.EXPLICIT_SORT"] != 0 || got["PG.LARGE_MATERIALIZATION"] != 0 {
				t.Fatal("AST-only analysis invented native symptoms")
			}
		})
	}
}

func TestDiagnosticMergeScope(t *testing.T) {
	base := func(table, alias, path, block, kind string) *analysis.Issue {
		return &analysis.Issue{Rule: "PG." + kind, Type: kind, Source: analysis.IssueSourceExplain, Schema: "public", Table: table, Targets: []analysis.SQLTarget{{Alias: alias, PlanPath: path, QueryBlockID: block}}, Suggestions: []*analysis.Suggestion{{ID: alias + path, Summary: table + path}}}
	}
	for _, tc := range []struct {
		name        string
		left, right *analysis.Issue
	}{
		{"different relations", base("users", "u", "0.0", "qb0", "SCAN"), base("orders", "o", "0.1", "qb0", "SCAN")},
		{"same physical table aliases", base("users", "u1", "0.0", "qb0", "SCAN"), base("users", "u2", "0.1", "qb0", "SCAN")},
		{"same alias different blocks", base("users", "u", "0.0", "qb0", "SCAN"), base("users", "u", "0.1", "qb1", "SCAN")},
		{"same node different symptoms", base("users", "u", "0", "qb0", "SCAN"), base("users", "u", "0", "qb0", "SORT")},
		{"covering index independent", base("users", "u", "0.0", "qb0", "INDEX_ONLY_SCAN"), base("users", "u", "0.1", "qb0", "SCAN")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			left := finalizeIssues([]*analysis.Issue{tc.left, tc.right}, DefaultRulePolicy(), analysis.SeverityPolicy{})
			right := finalizeIssues([]*analysis.Issue{tc.right, tc.left}, DefaultRulePolicy(), analysis.SeverityPolicy{})
			if len(left) != 2 || !reflect.DeepEqual(left, right) {
				t.Fatalf("distinct identity collapsed or order dependent: %+v", left)
			}
			for _, issue := range left {
				if len(issue.Suggestions) != 1 || issue.Suggestions[0].Summary != issue.Table+issue.Targets[0].PlanPath {
					t.Fatal("another relation/node evidence leaked")
				}
			}
		})
	}
}

func TestStaticCoordinationEvidence(t *testing.T) {
	for _, tc := range []struct{ sql, rule string }{
		{`SELECT id FROM events WHERE abs(id)=7`, "PG.PREDICATE_EXPRESSION"},
		{`SELECT id FROM events WHERE label LIKE '%x%'`, "PG.LEADING_WILDCARD_LIKE"},
		{`SELECT d.id FROM (SELECT id FROM events) d WHERE abs(d.id)=7`, "PG.PREDICATE_EXPRESSION"},
	} {
		t.Run(tc.rule+tc.sql, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			issues := NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement})
			fact := findIssueByRule(issues, tc.rule)
			if fact == nil {
				t.Fatalf("missing %s", tc.rule)
			}
			if fact.Source != analysis.IssueSourceAST || !predicateTargetsAreSyntaxOnly(fact) || fact.DescriptionRef == nil || fact.DescriptionRef.ID == predicateObservedScanMessage.ID {
				t.Fatalf("static evidence acquired a plan claim: %+v", fact)
			}
			for _, issue := range issues {
				if issue.Source == analysis.IssueSourceExplain || strings.Contains(issue.Rule, "SCAN") {
					t.Fatalf("invented plan issue: %+v", issue)
				}
			}
		})
	}
}

func TestOrderingStructuralFacts(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      map[string]int
	}{
		{"independent group notices", `SELECT a,b,c,d FROM t GROUP BY 1,a,b,c,d`, map[string]int{"PG.GROUP_BY_CONSTANT_OR_ORDINAL": 1, "PG.GROUP_BY_TOO_MANY": 1, "PG.GROUP_BY_WITHOUT_ORDER": 1}},
		{"too many group and order keys", `SELECT a,b,c,d,e FROM t GROUP BY a,b,c,d,e ORDER BY a,b,c,d,e`, map[string]int{"PG.GROUP_BY_TOO_MANY": 1, "PG.ORDER_BY_TOO_MANY": 1}},
		{"group literal", `SELECT a FROM t GROUP BY a,'x'`, map[string]int{"PG.GROUP_BY_CONSTANT_OR_ORDINAL": 1}},
		{"group ordinal", `SELECT a FROM t GROUP BY 1,a`, map[string]int{"PG.GROUP_BY_CONSTANT_OR_ORDINAL": 1}},
		{"different relations", `SELECT u.a,o.b FROM users u JOIN orders o ON u.id=o.user_id GROUP BY u.a,o.b`, map[string]int{"PG.GROUP_BY_DIFFERENT_RELATIONS": 1}},
		{"order literal", `SELECT a FROM t ORDER BY 'x',a`, map[string]int{"PG.ORDER_BY_CONSTANT": 1}},
		{"mixed directions", `SELECT a,b FROM t ORDER BY a ASC,b DESC`, map[string]int{"PG.MIXED_ORDER_DIRECTIONS": 1}},
		{"group no order", `SELECT a FROM t GROUP BY a`, map[string]int{"PG.GROUP_BY_WITHOUT_ORDER": 1}},
		{"random projection is not ordering expression", `SELECT random(),a FROM t GROUP BY a`, map[string]int{"PG.GROUP_BY_WITHOUT_ORDER": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			issues := NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement})
			got := rules(issues)
			for rule, count := range tc.want {
				if got[rule] != count {
					t.Fatalf("rule %s=%d want%d; all=%v", rule, got[rule], count, got)
				}
			}
			if got["PG.GROUP_BY_EXPRESSION"] != 0 || got["PG.ORDER_BY_EXPRESSION"] != 0 {
				t.Fatalf("structural/style issue masquerades as expression: %v", got)
			}
		})
	}
}

func TestNullComparisonSemantics(t *testing.T) {
	for _, tc := range []struct {
		predicate string
		want      int
	}{
		{"deleted_at = NULL", 1}, {"deleted_at IS NULL", 0}, {"deleted_at IS NOT NULL", 0}, {"deleted_at IS NOT DISTINCT FROM NULL", 0},
	} {
		t.Run(tc.predicate, func(t *testing.T) {
			statement, err := parser.Parse("SELECT id FROM users WHERE " + tc.predicate)
			if err != nil {
				t.Fatal(err)
			}
			got := rules(NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement}))
			if got["PG.NULL_COMPARISON"] != tc.want {
				t.Fatalf("NULL semantics count=%v want%d", got, tc.want)
			}
		})
	}
}

func TestDiagnosticMergeRetainsDifferentDDL(t *testing.T) {
	makeIssue := func(ddl string, priority int) *analysis.Issue {
		return &analysis.Issue{Suggestions: []*analysis.Suggestion{{
			ID: "same", Type: analysis.SuggestionIndex, Summary: "Add an index", Priority: priority,
			Action: &analysis.Action{Type: analysis.ActionSQL, SQL: ddl},
		}}}
	}
	first := makeIssue("CREATE INDEX ON items (a)", 1)
	duplicate := makeIssue("CREATE INDEX ON items (a)", 9)
	second := makeIssue("CREATE INDEX ON items (b)", 1)
	left := mergeDiagnosticIssue(mergeDiagnosticIssue(first, duplicate), second)
	right := mergeDiagnosticIssue(second, mergeDiagnosticIssue(duplicate, first))
	if !reflect.DeepEqual(left, right) {
		t.Fatal("suggestion merge depends on input order")
	}
	got := map[string]int{}
	for _, s := range left.Suggestions {
		got[s.Action.SQL] = s.Priority
	}
	want := map[string]int{"CREATE INDEX ON items (a)": 9, "CREATE INDEX ON items (b)": 1}
	if len(left.Suggestions) != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("merged actions=%v", got)
	}
}
