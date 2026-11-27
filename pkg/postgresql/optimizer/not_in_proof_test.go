package optimizer

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// These cases migrate direct-table and CTE nullability tests through PG's real
// parser/binder/catalog proof, including the syntax/metadata stage boundary.
func TestNotInProjectionNonNullProof(t *testing.T) {
	for _, tc := range []struct {
		name, projection string
		warn, staticWarn bool
	}{
		{"nullable", "SELECT nullable_id FROM owners", true, true},
		{"not null", "SELECT id FROM owners", false, true},
		{"coalesce fallback", "SELECT COALESCE(nullable_id, 0) FROM owners", false, false},
		{"coalesce null fallback", "SELECT COALESCE(nullable_id, NULL) FROM owners", true, true},
		{"nested fallback", "SELECT COALESCE(nullable_id, COALESCE(NULL, 0)) FROM owners", false, false},
		{"unknown function", "SELECT NULLIF(id, 1) FROM owners", true, true},
		{"cte renamed nonnull", "WITH ua AS (SELECT id AS user_id FROM owners) SELECT user_id FROM ua", false, true},
		{"cte nullable", "WITH ua AS (SELECT nullable_id AS user_id FROM owners) SELECT user_id FROM ua", true, true},
		{"cte materialized barrier", "WITH ua AS MATERIALIZED (SELECT id AS user_id FROM owners) SELECT user_id FROM ua", true, true},
		{"cte expression barrier", "WITH ua AS (SELECT NULLIF(id, 1) AS user_id FROM owners) SELECT user_id FROM ua", true, true},
		{"outer reference", "SELECT a.id FROM owners o", true, true},
		{"cte outer reference", "WITH ua AS (SELECT a.id FROM owners) SELECT id FROM ua", true, true},
		{"outer join null extension", "SELECT o.id FROM accounts x LEFT JOIN owners o ON o.id=x.id", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := notInCatalogContext(t, "SELECT a.id FROM accounts a WHERE a.id NOT IN ("+tc.projection+")")
			before, _ := json.Marshal(ctx)
			registry := NewRegistry(notInSubqueryNullSemanticsRule{})
			prepared, err := registry.PrepareAnalysis(context.Background(), ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(prepared.StaticFacts()); got != boolCount(tc.staticWarn) {
				t.Fatalf("static warnings=%d, want %v", got, tc.staticWarn)
			}
			issues, err := prepared.Continue(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(issues) != boolCount(tc.warn) {
				t.Fatalf("continued warnings=%#v, want %v", issues, tc.warn)
			}
			if direct := registry.Analyze(ctx); len(direct) != len(issues) {
				t.Fatalf("direct=%#v continued=%#v", direct, issues)
			}
			for _, issue := range issues {
				if issue.Type != "NOT_IN_SUBQUERY_NULL_SEMANTICS" || issue.Severity != analysis.SeverityWarning || issue.Location == nil || issue.Clause != "WHERE" || len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil {
					t.Fatalf("unsafe/null warning contract: %#v", issue)
				}
			}
			after, _ := json.Marshal(ctx)
			if string(before) != string(after) {
				t.Fatal("proof mutated input context")
			}
		})
	}
}

func boolCount(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestNotInCTEAncestorDefinition(t *testing.T) {
	ctx := notInCatalogContext(t, `WITH ua AS (SELECT id AS user_id FROM owners) SELECT a.id FROM accounts a WHERE a.id NOT IN (SELECT user_id FROM ua)`)
	if got := NewRegistry(notInSubqueryNullSemanticsRule{}).Analyze(ctx); len(got) != 0 {
		t.Fatalf("nonnull ancestor CTE warns: %#v", got)
	}
	ctx.Relations[1].Columns[0].Nullable = true
	if got := NewRegistry(notInSubqueryNullSemanticsRule{}).Analyze(ctx); len(got) != 1 {
		t.Fatalf("nullable ancestor CTE warning lost: %#v", got)
	}
}
