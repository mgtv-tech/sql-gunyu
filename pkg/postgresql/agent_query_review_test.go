package postgresql

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

func TestQueryReviewBuiltinOperatorSearchPath(t *testing.T) {
	for _, tc := range []struct {
		name string
		path []pgdb.NamespaceIdentity
		want bool
	}{
		{"missing context", nil, false},
		{"implicit catalog first", []pgdb.NamespaceIdentity{{OID: 11, Name: "pg_catalog"}, {OID: 2200, Name: "public"}}, true},
		{"catalog only", []pgdb.NamespaceIdentity{{OID: 11, Name: "pg_catalog"}}, true},
		{"shadowable catalog", []pgdb.NamespaceIdentity{{OID: 2200, Name: "public"}, {OID: 11, Name: "pg_catalog"}}, false},
		{"missing catalog", []pgdb.NamespaceIdentity{{OID: 2200, Name: "public"}}, false},
		{"wrong oid", []pgdb.NamespaceIdentity{{OID: 99, Name: "pg_catalog"}}, false},
		{"wrong name", []pgdb.NamespaceIdentity{{OID: 11, Name: "custom"}}, false},
		{"temporary namespace conservative", []pgdb.NamespaceIdentity{{OID: 9999, Name: "pg_temp_3"}, {OID: 11, Name: "pg_catalog"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := builtinOperatorsVisible(pgdb.PlanningContext{SearchPath: tc.path}); got != tc.want {
				t.Fatalf("visible=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestQueryReviewAgentStaticLanguageAndDeterminism(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "", WithLanguage("zh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	for _, tc := range []struct {
		sql      string
		rule     string
		severity analysis.Severity
	}{
		{`SELECT a.id FROM a, b JOIN c ON b.id = c.id`, "PG.MIXED_JOIN_SYNTAX", analysis.SeverityNotice},
		{`SELECT id AS duplicate, name AS duplicate FROM events`, "PG.DUPLICATE_OUTPUT_ALIAS", analysis.SeverityNotice},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			var descriptions []string
			for _, language := range []string{"", "en", "zh-CN"} {
				options := []analysis.RequestOption{analysis.WithLanguage(language)}
				first, err := agent.AnalyzeStatic(ctx, tc.sql, options...)
				if err != nil {
					t.Fatal(err)
				}
				second, err := agent.AnalyzeStatic(ctx, tc.sql, options...)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(first.Issues, second.Issues) {
					t.Fatalf("nondeterministic issues: %#v / %#v", first.Issues, second.Issues)
				}
				var matched *analysis.Issue
				for _, issue := range first.Issues {
					if issue.Rule == tc.rule {
						if matched != nil {
							t.Fatalf("duplicate issue: %#v", issue)
						}
						matched = issue
					}
				}
				if matched == nil || matched.Source != analysis.IssueSourceAST || matched.Severity != tc.severity || matched.Type != strings.TrimPrefix(tc.rule, "PG.") || matched.Description.Text == "" || matched.Location == nil {
					t.Fatalf("static semantic fields: %#v", matched)
				}
				for _, suggestion := range matched.Suggestions {
					if suggestion != nil && suggestion.Action != nil {
						t.Fatalf("query review emitted an automatic rewrite: %#v", suggestion)
					}
				}
				descriptions = append(descriptions, matched.Description.Text)
			}
			if descriptions[0] != descriptions[2] || descriptions[0] == descriptions[1] {
				t.Fatalf("request override/default language: %#v", descriptions)
			}
		})
	}
}

func TestQueryReviewAgentOfflineCatalogBoundary(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	catalogRules := map[string]bool{
		"PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX": true,
		"PG.PARTITION_KEY_NOT_FILTERED":         true,
		"PG.OR_TO_SCALAR_ARRAY_CANDIDATE":       true,
		"PG.OUTER_JOIN_FILTER_REJECTS_NULLS":    true,
		"PG.NATURAL_JOIN_SCHEMA_COUPLING":       true,
		"PG.UNUSED_OUTER_JOIN":                  true,
		"PG.LIMIT_ORDER_NOT_UNIQUE":             true,
		"PG.REDUNDANT_GROUP_BY_EQUALITY":        true,
		"PG.HAVING_ROW_FILTER_CANDIDATE":        true,
		"PG.COUNT_NULLABLE_COLUMN":              true,
		"PG.NULLABLE_SUM_RESULT":                true,
		"PG.REDUNDANT_DISTINCT":                 true,
		"PG.DATE_LITERAL_IMPLICIT_CAST":         true,
	}
	for _, sql := range []string{
		`SELECT id FROM events WHERE id = 1`,
		`SELECT id FROM events WHERE id = 1 OR id = 2 OR id = 3`,
		`SELECT a.id FROM a LEFT JOIN b ON a.id = b.id WHERE b.id > 0`,
		`SELECT a.id FROM a NATURAL JOIN b`,
		`SELECT a.id FROM a LEFT JOIN b ON a.id = b.id`,
		`SELECT id FROM events ORDER BY id LIMIT 10`,
		`SELECT id FROM events WHERE id = 7 GROUP BY id`,
		`SELECT id, count(*) FROM events GROUP BY id HAVING id > 0`,
		`SELECT count(value), sum(value) FROM events`,
		`SELECT DISTINCT id FROM events`,
		`SELECT id FROM events WHERE created_at = '01/02/2025'`,
	} {
		result, err := agent.AnalyzeStatic(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		for _, issue := range result.Issues {
			if catalogRules[issue.Rule] {
				t.Fatalf("offline rule borrowed unavailable catalog or plan for %q: %#v", sql, issue)
			}
		}
	}
}
