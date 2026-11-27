package optimizer

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestWithoutWhereSourceFacts(t *testing.T) {
	for _, tc := range []struct {
		query  string
		blocks []string
	}{
		{`SELECT id FROM users`, []string{"qb0"}},
		{`SELECT id FROM users WHERE id=1`, nil},
		{`SELECT id FROM users WHERE true`, nil},
		{`SELECT 1`, nil},
		{`SELECT id FROM users LIMIT 1`, []string{"qb0"}},
		{`SELECT d.id FROM (SELECT id FROM users) d WHERE d.id=1`, []string{"qb1"}},
		{`SELECT d.id FROM (SELECT id FROM users WHERE id=1) d`, []string{"qb0"}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			statement, err := parser.Parse(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := locale.NewCatalog()
			if err != nil {
				t.Fatal(err)
			}
			registry := NewRegistry(selectWithoutWhereRule{})
			for _, language := range []string{"en", "zh-CN", "unknown"} {
				issues := registry.Analyze(&AnalyzeContext{Statement: statement, Catalog: catalog, Language: language})
				var blocks []string
				for _, issue := range issues {
					if issue.Rule != "PG.SELECT_WITHOUT_WHERE" || issue.Source != analysis.IssueSourceAST || issue.Severity != analysis.SeverityWarning || len(issue.Targets) != 1 || issue.Targets[0].PlanPath != "" || issue.DescriptionRef.ID != selectWithoutWhereSyntaxMessage.ID {
						t.Fatalf("syntax borrowed evidence=%#v", issue)
					}
					blocks = append(blocks, issue.Targets[0].QueryBlockID)
					if language == "zh-CN" && !strings.Contains(issue.Description.Text, "没有 WHERE") {
						t.Fatal("missing Chinese source-only description")
					}
				}
				if !reflect.DeepEqual(blocks, tc.blocks) {
					t.Fatalf("query blocks=%v want%v", blocks, tc.blocks)
				}
			}
		})
	}
}

func TestWithoutWhereConfiguredTableBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		rows        float64
		want        analysis.Severity
	}{
		{"below", `SELECT id FROM users`, 19, analysis.SeverityWarning},
		{"at configured boundary", `SELECT id FROM users`, 20, analysis.SeverityError},
		{"unknown", `SELECT id FROM users`, -1, analysis.SeverityWarning},
		{"limited", `SELECT id FROM users LIMIT 1`, 100000, analysis.SeverityWarning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := migrationDynamicContext(t, tc.query)
			ctx.Relations[0].Tuples = tc.rows
			policy := analysis.DefaultDiagnosticPolicy()
			policy.Thresholds.LargeTableRows = 20
			registry := newRegistry(DefaultRulePolicy(), policy, selectWithoutWhereRule{})
			prepared, err := registry.PrepareAnalysis(context.Background(), ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(prepared.StaticFacts()) != 1 || prepared.StaticFacts()[0].Severity != analysis.SeverityWarning {
				t.Fatal("static stage borrowed table size")
			}
			issues, err := prepared.Continue(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(issues) != 1 || issues[0].Severity != tc.want {
				t.Fatalf("configured severity=%#v want%v", issues, tc.want)
			}
			if !reflect.DeepEqual(issues, registry.Analyze(ctx)) {
				t.Fatal("direct/staged unfiltered facts differ")
			}
			if tc.want == analysis.SeverityError && (issues[0].DescriptionRef.ID != selectWithoutWhereCatalogMessage.ID || issues[0].DescriptionRef.Args["Rows"] != tc.rows) {
				t.Fatalf("catalog threshold evidence missing=%#v", issues[0])
			}
		})
	}
}
