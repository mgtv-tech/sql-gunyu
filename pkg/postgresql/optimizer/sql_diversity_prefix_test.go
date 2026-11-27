package optimizer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
)

// Adapt the MySQL minimal/negative/nested and cross-table OR variants to the
// PostgreSQL catalog-backed leading-key diagnostic. Suppression is deliberately
// not treated as proof of a usable native access path.
func TestSQLDiversityCompositePrefixDiagnosticsKeepAliasScope(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      bool
	}{
		{"minimal missing prefix", `SELECT id FROM events WHERE id = 7`, true},
		{"AND supplies prefix", `SELECT id FROM events WHERE label = 'x' AND id = 7`, false},
		{"OR target values still lack prefix", `SELECT id FROM events WHERE id = 7 OR id = 8`, true},
		{"common AND prefix around OR", `SELECT id FROM events WHERE label = 'x' AND (id = 7 OR id = 8)`, false},
		{"other alias AND cannot supply prefix", `SELECT a.id FROM events a JOIN events b ON a.id = b.id WHERE a.id = 7 AND b.label = 'x'`, true},
		{"other alias OR cannot supply prefix", `SELECT a.id FROM events a JOIN events b ON a.id = b.id WHERE a.id = 7 AND (b.label = 'x' OR b.label = 'y')`, true},
		{"same alias common prefix", `SELECT a.id FROM events a JOIN events b ON a.id = b.id WHERE a.label = 'x' AND (a.id = 7 OR a.id = 8)`, false},
		{"unbound self join column is not proof", `SELECT a.id FROM events a JOIN events b ON a.id = b.id WHERE id = 7`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := whereIndexContext(t, tc.sql, catalogTestIndex("btree", "label", "id"))
			ctx.Catalog = catalog
			var english string
			for _, language := range []string{"en", "zh-CN"} {
				ctx.Language = language
				issues := whereIndexIssues(ctx)
				if !tc.want {
					if len(issues) != 0 {
						t.Fatalf("uncertain or covered predicate emitted a diagnostic: %#v", issues)
					}
					continue
				}
				if len(issues) != 1 {
					t.Fatalf("issues=%#v want one leading-key diagnostic", issues)
				}
				issue := issues[0]
				if issue.Rule != "PG.COMPOSITE_INDEX_LEADING_COLUMN" || issue.Type != "COMPOSITE_INDEX_LEADING_COLUMN" || issue.Source != analysis.IssueSourceCombined || issue.Category != "PERFORMANCE" || issue.Severity != analysis.SeverityInfo || issue.Clause != "WHERE" || issue.Schema != "public" || issue.Table != "events" || issue.Column != "id" || len(issue.Suggestions) != 0 {
					t.Fatalf("unstable or overclaimed issue: %#v", issue)
				}
				if issue.Location == nil || issue.Location.StartOffset < strings.Index(tc.sql, " WHERE ") || issue.Location.EndOffset > len(tc.sql) || issue.Location.EndOffset <= issue.Location.StartOffset {
					t.Fatalf("diagnostic lost the WHERE source range: %#v", issue.Location)
				}
				if source := tc.sql[issue.Location.StartOffset:issue.Location.EndOffset]; source != "id" && source != "a.id" {
					t.Fatalf("diagnostic attributed another alias/predicate: %q", source)
				}
				if language == "en" {
					english = issue.Description.Text
				} else if issue.Description.Text == english || !strings.Contains(issue.Description.Text, "索引") {
					t.Fatalf("language selection failed: en=%q zh=%q", english, issue.Description.Text)
				}
				if repeated := whereIndexIssues(ctx); !reflect.DeepEqual(issues, repeated) {
					t.Fatalf("diagnostic is not deterministic: first=%#v repeated=%#v", issues, repeated)
				}
			}
		})
	}
}
